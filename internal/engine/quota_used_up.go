package engine

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

func (s *session) resolveQuotaReset(ctx context.Context, c workflow.Candidate, a *store.Attempt, ended time.Time) {
	a.EndedAt = ended.UTC().Format(time.RFC3339Nano)
	q := a.QuotaUsedUp
	if q.ResetAfter != 0 {
		q.ResetsAt = ended.Add(q.ResetAfter).UTC()
	}
	if resetter, ok := s.agents[c.Harness].(agent.QuotaResetter); ok {
		if reset := resetter.ResetFrom(c.Model, a.Message); reset != nil {
			ctx, cancel := context.WithTimeout(ctx, quickQuotaTimeout)
			defer cancel()
			q.ResetsAt = reset(s.quota(ctx, accountKey{c.Harness, c.Account}, []string{c.Model}, true).Windows)
		}
	}
	if !q.ResetsAt.After(time.Now()) {
		q.ResetsAt = time.Time{}
	}
}

type QuotaUsedUpView struct {
	Agents        []QuotaAgent        `json:"agents"`
	EarliestReset time.Time           `json:"earliest_reset,omitzero"`
	AccountOffer  *store.AccountOffer `json:"account_offer,omitempty"`
}

type AttemptRef struct {
	Attempt int    `json:"attempt"`
	Harness string `json:"harness"`
	Account string `json:"account,omitempty"`
	Model   string `json:"model,omitempty"`
}

type QuotaAttemptRef struct {
	AttemptRef
	Effort string `json:"effort,omitempty"`
}

type QuotaAgent struct {
	QuotaAttemptRef
	Message  string           `json:"message"`
	ResetsAt time.Time        `json:"resets_at,omitzero"`
	TookOver *QuotaAttemptRef `json:"took_over,omitempty"`
}

func quotaCandidate(a store.Attempt) workflow.Candidate {
	return attemptCandidate(&a)
}

func quotaAttemptRef(a store.Attempt) QuotaAttemptRef {
	return QuotaAttemptRef{AttemptRef: attemptRef(a), Effort: a.Effort}
}

func attemptRef(a store.Attempt) AttemptRef {
	return AttemptRef{Attempt: a.Number, Harness: a.Harness, Account: a.Account, Model: a.Model}
}

// latestRun finds the last chain of attempts in an ordered step history.
func latestRun(attempts []store.Attempt) []store.Attempt {
	if len(attempts) == 0 {
		return nil
	}
	start := len(attempts) - 1
	for start > 0 && attempts[start-1].GaveWay {
		start--
	}
	return attempts[start:]
}

// quotaUsedUp describes the latest run in an ordered history of one step.
func quotaUsedUp(attempts []store.Attempt, status, reason string) *QuotaUsedUpView {
	attempts = latestRun(attempts)
	view := &QuotaUsedUpView{}
	seen := map[workflow.Candidate]int{}
	last := map[workflow.Candidate]*agent.QuotaUsedUp{}
	for i, a := range attempts {
		if a.AccountOffer != nil {
			view.AccountOffer = a.AccountOffer
		}
		key := quotaCandidate(a)
		last[key] = a.QuotaUsedUp
		if a.QuotaUsedUp == nil {
			continue
		}
		row := QuotaAgent{QuotaAttemptRef: quotaAttemptRef(a), Message: a.Message, ResetsAt: a.QuotaUsedUp.ResetsAt}
		for _, next := range attempts[i+1:] {
			if quotaCandidate(next) != key {
				ref := quotaAttemptRef(next)
				row.TookOver = &ref
				break
			}
		}
		if at, exists := seen[key]; exists {
			view.Agents[at] = row
		} else {
			seen[key] = len(view.Agents)
			view.Agents = append(view.Agents, row)
		}
	}
	if len(view.Agents) == 0 {
		return nil
	}
	if status == failed && reason == "agent_failed" {
		for _, q := range last {
			if q == nil {
				view.EarliestReset = time.Time{}
				break
			}
			if !q.ResetsAt.IsZero() && (view.EarliestReset.IsZero() || q.ResetsAt.Before(view.EarliestReset)) {
				view.EarliestReset = q.ResetsAt
			}
		}
	}
	return view
}

type QuotaWarning struct {
	Harness  string    `json:"harness"`
	Account  string    `json:"account,omitempty"`
	Model    string    `json:"model,omitempty"`
	Steps    []string  `json:"steps"`
	RanOutAt string    `json:"ran_out_at"`
	ResetsAt time.Time `json:"resets_at,omitzero"`
}

type quotaStep struct {
	id     string
	agents []workflow.Candidate
}

type quotaIdentity struct{ harness, model, account string }

// stillWithoutQuota reports only the exhausted prefix of each offered step.
func stillWithoutQuota(attempts []store.Attempt, steps []quotaStep, now time.Time) []QuotaWarning {
	type history struct {
		failure    store.Attempt
		ended      time.Time
		laterStart time.Time
	}
	latest := map[quotaIdentity]history{}
	for _, a := range attempts {
		key := quotaIdentity{a.Harness, a.Model, a.Account}
		h := latest[key]
		if a.QuotaUsedUp != nil {
			at, _ := time.Parse(time.RFC3339Nano, a.EndedAt)
			if at.After(h.ended) {
				h.failure, h.ended = a, at
			}
		} else if a.AgentExited && a.EndedAt != "" {
			at, _ := time.Parse(time.RFC3339Nano, a.StartedAt)
			if at.After(h.laterStart) {
				h.laterStart = at
			}
		}
		latest[key] = h
	}
	var warnings []QuotaWarning
	rows := map[quotaIdentity]int{}
	for _, step := range steps {
		for _, a := range step.agents {
			key := quotaIdentity{a.Harness, a.Model, a.Account}
			h := latest[key]
			q := h.failure.QuotaUsedUp
			if q == nil || h.laterStart.After(h.ended) || !q.ResetsAt.IsZero() && !q.ResetsAt.After(now) {
				break
			}
			i, exists := rows[key]
			if !exists {
				i = len(warnings)
				rows[key] = i
				warnings = append(warnings, QuotaWarning{Harness: key.harness, Model: key.model, Account: key.account, RanOutAt: h.failure.EndedAt, ResetsAt: q.ResetsAt})
			}
			if !slices.Contains(warnings[i].Steps, step.id) {
				warnings[i].Steps = append(warnings[i].Steps, step.id)
			}
		}
	}
	return warnings
}

func (s *session) quotaWarnings(ctx context.Context, offered []*workflow.Step, events []store.Event) ([]QuotaWarning, error) {
	if len(offered) == 0 {
		return nil, nil
	}
	attemptEvents, err := s.st.AttemptEvents(ctx, s.exec.ID, "")
	if err != nil {
		return nil, err
	}
	details := readAttemptDetails(attemptEvents)
	hasQuota := false
	for _, d := range details {
		if d.QuotaUsedUp != nil {
			hasQuota = true
			break
		}
	}
	if !hasQuota {
		return nil, nil
	}
	attempts, err := s.st.AttemptTimeline(ctx, s.exec.ID)
	if err != nil {
		return nil, err
	}
	applyAttemptDetails(attempts, details)
	var steps []quotaStep
	local, _ := s.localRunAccounts()
	var registered []savedAccount
	if local.dir != "" {
		registered, _ = local.snapshot(ctx)
	}
	accounts := &runAccounts{}
	if len(registered) > 0 {
		s.accountHistory(ctx, accounts)
	}
	for _, def := range offered {
		st, _, err := s.work(def.ID)
		if err != nil {
			continue
		}
		plan, err := s.runCandidates(ctx, st, def, RunOptions{}, events, false)
		if err == nil {
			var candidates []workflow.Candidate
			for _, c := range plan.agents {
				candidates = append(candidates, c)
				for _, row := range registered {
					if c.Account == "" && row.CLI == c.Harness && accounts.permitted(row) {
						alternate := c
						alternate.Account = row.Alias
						candidates = append(candidates, alternate)
					}
				}
			}
			steps = append(steps, quotaStep{def.ID, candidates})
		}
	}
	return stillWithoutQuota(attempts, steps, time.Now()), nil
}

type attemptKey struct {
	step   string
	number int
}

type attemptDetail struct {
	Attempt         int                    `json:"attempt"`
	Harness         string                 `json:"harness"`
	Account         string                 `json:"account"`
	AccountChosen   bool                   `json:"account_chosen"`
	AccountOffer    *store.AccountOffer    `json:"account_offer"`
	AccountWarnings []store.AccountWarning `json:"account_warnings"`
	Warning         string                 `json:"warning"`
	CLIVersion      string                 `json:"cli_version"`
	QuotaUsedUp     *agent.QuotaUsedUp     `json:"quota_used_up"`
	GaveWay         bool                   `json:"gave_way"`
	AgentExited     bool                   `json:"agent_exited"`
}

func readAttemptDetails(events []store.Event) map[attemptKey]attemptDetail {
	details := map[attemptKey]attemptDetail{}
	for _, ev := range events {
		var d attemptDetail
		if json.Unmarshal(ev.Detail, &d) != nil {
			continue
		}
		key := attemptKey{ev.Step, d.Attempt}
		previous := details[key]
		if ev.Type != "attempt_started" {
			d.Account = previous.Account
		}
		if d.AccountOffer == nil {
			d.AccountOffer = previous.AccountOffer
		}
		if d.Warning == "" {
			d.Warning = previous.Warning
		}
		if ev.Type == "attempt_interrupted" {
			// A runner can die between attempts. That closes the run while
			// preserving the evidence of the CLI that already finished.
			d.QuotaUsedUp, d.CLIVersion, d.AgentExited = previous.QuotaUsedUp, previous.CLIVersion, previous.AgentExited
		}
		details[key] = d
	}
	return details
}

func applyAttemptDetails(attempts []store.Attempt, details map[attemptKey]attemptDetail) {
	for i := range attempts {
		a := &attempts[i]
		d := details[attemptKey{a.Step, a.Number}]
		a.Account, a.AccountOffer = d.Account, d.AccountOffer
		a.AccountWarnings = d.AccountWarnings
		if a.Status != running {
			a.CLIVersion, a.QuotaUsedUp, a.GaveWay = d.CLIVersion, d.QuotaUsedUp, d.GaveWay
			a.AgentExited = d.AgentExited || a.Status == succeeded && a.Harness != ""
		}
		if a.Warning == "" {
			a.Warning = d.Warning
		}
	}
}
