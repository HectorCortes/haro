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
			q.ResetsAt = reset(s.quota(ctx, c.Harness, []string{c.Model}, true).Windows)
		}
	}
	if !q.ResetsAt.After(time.Now()) {
		q.ResetsAt = time.Time{}
	}
}

type QuotaUsedUpView struct {
	Agents        []QuotaAgent `json:"agents"`
	EarliestReset time.Time    `json:"earliest_reset,omitzero"`
}

type QuotaAttemptRef struct {
	Attempt int    `json:"attempt"`
	Harness string `json:"harness"`
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
}

type QuotaAgent struct {
	QuotaAttemptRef
	Message  string           `json:"message"`
	ResetsAt time.Time        `json:"resets_at,omitzero"`
	TookOver *QuotaAttemptRef `json:"took_over,omitempty"`
}

func quotaCandidate(a store.Attempt) workflow.Candidate {
	return workflow.Candidate{Harness: a.Harness, Model: a.Model, Effort: a.Effort}
}

func quotaAttemptRef(a store.Attempt) QuotaAttemptRef {
	return QuotaAttemptRef{Attempt: a.Number, Harness: a.Harness, Model: a.Model, Effort: a.Effort}
}

// quotaUsedUp describes the latest run in an ordered history of one step.
func quotaUsedUp(attempts []store.Attempt, status, reason string) *QuotaUsedUpView {
	if len(attempts) == 0 {
		return nil
	}
	start := len(attempts) - 1
	for start > 0 && attempts[start-1].GaveWay {
		start--
	}
	attempts = attempts[start:]
	view := &QuotaUsedUpView{}
	seen := map[workflow.Candidate]int{}
	last := map[workflow.Candidate]*agent.QuotaUsedUp{}
	for i, a := range attempts {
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
	Model    string    `json:"model,omitempty"`
	Steps    []string  `json:"steps"`
	RanOutAt string    `json:"ran_out_at"`
	ResetsAt time.Time `json:"resets_at,omitzero"`
}

type quotaStep struct {
	id     string
	agents []workflow.Candidate
}

type quotaIdentity struct{ harness, model string }

// stillWithoutQuota reports only the exhausted prefix of each offered step.
func stillWithoutQuota(attempts []store.Attempt, steps []quotaStep, now time.Time) []QuotaWarning {
	type history struct {
		failure    store.Attempt
		ended      time.Time
		laterStart time.Time
	}
	latest := map[quotaIdentity]history{}
	for _, a := range attempts {
		key := quotaIdentity{a.Harness, a.Model}
		h := latest[key]
		if a.QuotaUsedUp != nil {
			at, _ := time.Parse(time.RFC3339Nano, a.EndedAt)
			if at.After(h.ended) {
				h.failure, h.ended = a, at
			}
		} else if quotaClearedBy(a) {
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
			key := quotaIdentity{a.Harness, a.Model}
			h := latest[key]
			q := h.failure.QuotaUsedUp
			if q == nil || h.laterStart.After(h.ended) || !q.ResetsAt.IsZero() && !q.ResetsAt.After(now) {
				break
			}
			i, exists := rows[key]
			if !exists {
				i = len(warnings)
				rows[key] = i
				warnings = append(warnings, QuotaWarning{Harness: key.harness, Model: key.model, RanOutAt: h.failure.EndedAt, ResetsAt: q.ResetsAt})
			}
			if !slices.Contains(warnings[i].Steps, step.id) {
				warnings[i].Steps = append(warnings[i].Steps, step.id)
			}
		}
	}
	return warnings
}

func quotaClearedBy(a store.Attempt) bool {
	if a.EndedAt == "" || a.Harness == "" {
		return false
	}
	if a.Status == succeeded {
		return true
	}
	if a.Status != failed {
		return false
	}
	switch a.Reason {
	case "agent_failed":
		return a.AgentStarted
	case accessNeeded, permissionDenied, reportedFailure, "invalid_result", "invalid_verdict":
		return true // these outcomes come from a CLI run or the result it left
	default:
		return false
	}
}

func (s *session) quotaWarnings(ctx context.Context, steps []quotaStep) ([]QuotaWarning, error) {
	if len(steps) == 0 {
		return nil, nil
	}
	events, err := s.st.AttemptEvents(ctx, s.exec.ID, "")
	if err != nil {
		return nil, err
	}
	details := readAttemptDetails(events)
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
	return stillWithoutQuota(attempts, steps, time.Now()), nil
}

type attemptKey struct {
	step   string
	number int
}

type attemptDetail struct {
	Attempt      int                `json:"attempt"`
	Warning      string             `json:"warning"`
	CLIVersion   string             `json:"cli_version"`
	QuotaUsedUp  *agent.QuotaUsedUp `json:"quota_used_up"`
	GaveWay      bool               `json:"gave_way"`
	AgentStarted bool               `json:"agent_started"`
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
		if d.Warning == "" {
			d.Warning = previous.Warning
		}
		if ev.Type == "attempt_interrupted" {
			// A runner can die between attempts. That closes the run while
			// preserving the evidence of the CLI that already finished.
			d.QuotaUsedUp, d.CLIVersion, d.AgentStarted = previous.QuotaUsedUp, previous.CLIVersion, previous.AgentStarted
		}
		details[key] = d
	}
	return details
}

func applyAttemptDetails(attempts []store.Attempt, details map[attemptKey]attemptDetail) {
	for i := range attempts {
		a := &attempts[i]
		d := details[attemptKey{a.Step, a.Number}]
		if a.Status != running {
			a.CLIVersion, a.QuotaUsedUp, a.GaveWay, a.AgentStarted = d.CLIVersion, d.QuotaUsedUp, d.GaveWay, d.AgentStarted
		}
		if a.Warning == "" {
			a.Warning = d.Warning
		}
	}
}
