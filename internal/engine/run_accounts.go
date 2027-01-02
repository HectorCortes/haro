package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

type accountKey struct{ harness, alias string }

type quotaExhaustion struct {
	since, last, until time.Time
}

type runAccounts struct {
	local           Accounts
	rows            []savedAccount
	exhausted       map[accountKey]quotaExhaustion
	allowed         map[accountKey]time.Time
	offered         map[accountKey]time.Time
	quotaTried      map[workflow.Candidate]bool
	warnings        []string
	accountWarnings []store.AccountWarning
	explicit        string
	registryErr     error
	unchecked       bool // take sign-ins for granted, to answer status
}

func (e *Engine) localRunAccounts() (Accounts, error) {
	local, err := LocalAccounts(e.agents)
	local.engine = e
	return local, err
}

func (e *Engine) accountEnv(harness, folder string, env []string) []string {
	adapter, ok := e.agents[harness].(agent.AccountCLI)
	if !ok {
		return env
	}
	if folder != "" {
		return adapter.AccountEnv(env, folder)
	}
	if local, err := e.localRunAccounts(); err == nil {
		return adapter.AccountMainEnv(env, local.home, local.dir)
	}
	return env
}

func (s *session) loadRunAccounts(ctx context.Context, explicit string) *runAccounts {
	r := &runAccounts{explicit: explicit}
	local, err := s.localRunAccounts()
	if err == nil {
		r.local = local
		r.refresh(ctx)
	} else {
		r.registryErr = err
		r.warnings = append(r.warnings, err.Error())
		r.accountWarnings = append(r.accountWarnings, store.AccountWarning{Status: "registry"})
	}
	s.accountHistory(ctx, r)
	return r
}

func (r *runAccounts) refresh(parent context.Context) {
	if r.local.dir == "" {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	rows, err := r.local.snapshot(ctx)
	if parent.Err() != nil {
		return // stopped: this says nothing about the registry
	}
	r.rows, r.registryErr = rows, err
	if err := r.registryErr; err != nil && !slices.Contains(r.warnings, err.Error()) {
		r.warnings = append(r.warnings, err.Error())
		r.accountWarnings = append(r.accountWarnings, store.AccountWarning{Status: "registry"})
	}
}

// Account decisions use completed attempt events, serialized by the execution
// lock. Running attempts keep their account even if a parallel part runs out.
func (s *session) accountHistory(ctx context.Context, r *runAccounts) {
	r.exhausted = make(map[accountKey]quotaExhaustion)
	r.allowed = make(map[accountKey]time.Time)
	r.offered = make(map[accountKey]time.Time)
	events, err := s.st.AttemptEvents(ctx, s.exec.ID, "")
	if err != nil {
		r.warnings = append(r.warnings, "Haro could not read the recorded account choices.")
		return
	}
	type recordedStart struct {
		key accountKey
		at  time.Time
	}
	starts := make(map[attemptKey]recordedStart)
	for _, event := range events {
		var d attemptDetail
		if json.Unmarshal(event.Detail, &d) != nil {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, event.At)
		key := attemptKey{event.Step, d.Attempt}
		if event.Type == "attempt_started" {
			start := recordedStart{accountKey{d.Harness, d.Account}, at}
			starts[key] = start
			if d.AccountChosen {
				r.allowed[start.key] = at
			}
			continue
		}
		start := starts[key]
		if _, ok := s.agents[start.key.harness].(agent.AccountCLI); !ok {
			continue
		}
		switch {
		case d.QuotaUsedUp != nil:
			since := at
			if old := r.exhausted[start.key]; old.until.After(at) {
				since = old.since
			}
			until := d.QuotaUsedUp.ResetsAt
			if until.IsZero() {
				until = at.Add(time.Hour)
			}
			r.exhausted[start.key] = quotaExhaustion{since, at, until}
		case (d.AgentExited || event.Type == "attempt_succeeded") && start.at.After(r.exhausted[start.key].last):
			delete(r.exhausted, start.key)
		}
		if offer := d.AccountOffer; offer != nil {
			r.offered[accountKey{offer.Harness, offer.Account}] = at
		}
	}
}

func (r *runAccounts) row(key accountKey) (savedAccount, bool) {
	for _, row := range r.rows {
		if row.CLI == key.harness && row.Alias == key.alias {
			return row, true
		}
	}
	return savedAccount{}, false
}

func (r *runAccounts) hasRegistered(harness string) bool {
	return slices.ContainsFunc(r.rows, func(row savedAccount) bool {
		return row.CLI == harness && row.Ready
	})
}

func (r *runAccounts) selectCandidates(ctx context.Context, candidates []workflow.Candidate, o RunOptions) error {
	alias := o.Account
	first := -1
	if alias != "" {
		first = slices.IndexFunc(candidates, func(c workflow.Candidate) bool {
			_, ok := r.local.agents[c.Harness].(agent.AccountCLI)
			return ok
		})
	}
	if alias != "" && alias != "main" {
		if err := checkAccountAlias(alias); err != nil {
			return err
		}
		if r.registryErr != nil {
			return r.registryErr
		}
		// --account goes to the first agent that can have accounts, unless
		// the user also chose how the first one runs.
		if first < 0 || first > 0 && (o.Harness != "" || o.Model != "" || o.Effort != "") {
			return fail("invalid_argument", "--account %s needs --harness claude.", alias)
		}
		chosen := candidates[first]
		copy(candidates[1:first+1], candidates[:first])
		candidates[0] = chosen
		first = 0
	}
	for i, c := range candidates {
		if i != first {
			candidates[i] = r.selectCandidate(ctx, c)
			continue
		}
		c.Account = ""
		if alias != "main" {
			c.Account = alias
			if _, err := r.usable(ctx, c); err != nil {
				return err
			}
		}
		candidates[i] = c
	}
	return nil
}

func (r *runAccounts) usable(ctx context.Context, c workflow.Candidate) (string, error) {
	if c.Account == "" {
		return "", nil
	}
	row, ok := r.row(accountKey{c.Harness, c.Account})
	if !ok {
		return "", fail("account_not_found", "There is no account %q of %s. See haro account.", c.Account, c.Harness)
	}
	adapter, err := r.local.adapter(c.Harness)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	view, err := r.local.check(ctx, row, adapter)
	switch {
	case err != nil:
		return "", err
	case view.Status == accountMissing:
		return "", fail("account_unusable", "%q has no account folder. Run haro account add %s %s.", c.Account, c.Harness, c.Account).with("status", accountMissing)
	case view.Status == accountOut:
		return "", fail("account_unusable", "%q is signed out. Run: %s", c.Account, view.SignIn).with("status", accountOut)
	case !row.Ready:
		return "", fail("account_unusable", "Finish adding %q with haro account add %s %s.", c.Account, c.Harness, c.Account)
	}
	return row.Folder, nil
}

func (r *runAccounts) available(ctx context.Context, c workflow.Candidate) bool {
	if r.unchecked {
		return true
	}
	if _, err := r.usable(ctx, c); err != nil {
		r.warn(c, err)
		return false
	}
	return true
}

func (r *runAccounts) warn(c workflow.Candidate, err error) {
	if msg := err.Error(); !slices.Contains(r.warnings, msg) {
		r.warnings = append(r.warnings, msg)
	}
	status := "unavailable"
	var info *Error
	if errors.As(err, &info) {
		if reported, ok := info.Details["status"].(string); ok {
			status = reported
		}
	}
	warning := store.AccountWarning{Harness: c.Harness, Account: c.Account, Status: status}
	if !slices.Contains(r.accountWarnings, warning) {
		r.accountWarnings = append(r.accountWarnings, warning)
	}
}

func (e *Engine) accountWarning(w store.AccountWarning) string {
	switch w.Status {
	case "registry":
		return accountStoreError().Error()
	case accountMissing:
		return fmt.Sprintf("%q has no account folder. Run haro account add %s %s.", w.Account, w.Harness, w.Account)
	case accountOut:
		if local, err := e.localRunAccounts(); err == nil && validAccountAlias(w.Account) {
			if adapter, err := local.adapter(w.Harness); err == nil {
				folder := filepath.Join(local.dir, w.Harness, w.Account)
				return fmt.Sprintf("%q is signed out. Run: %s", w.Account, adapter.AccountCommand(folder, true))
			}
		}
	}
	return fmt.Sprintf("Cannot use %q. See haro account.", w.Account)
}

func (r *runAccounts) out(c workflow.Candidate) bool {
	return r.exhausted[accountKey{c.Harness, c.Account}].until.After(time.Now())
}

func (r *runAccounts) permitted(row savedAccount) bool {
	main := r.exhausted[accountKey{row.CLI, ""}]
	key := accountKey{row.CLI, row.Alias}
	return row.Ready && (row.Use == "automatic" || main.until.After(time.Now()) && !r.allowed[key].Before(main.since))
}

// replacement considers only registered accounts with permission for this
// quota window. The main account is eligible again once its window resets.
func (r *runAccounts) replacement(ctx context.Context, c workflow.Candidate) workflow.Candidate {
	main := c
	main.Account = ""
	if !r.out(main) && !r.quotaTried[main] {
		return main
	}
	for _, row := range r.rows {
		if row.CLI != c.Harness || !r.permitted(row) {
			continue
		}
		next := main
		next.Account = row.Alias
		if !r.out(next) && !r.quotaTried[next] && r.available(ctx, next) {
			return next
		}
	}
	return c
}

func (s *session) nextAccounts(ctx context.Context, a *store.Attempt, continued bool, rest []workflow.Candidate) []workflow.Candidate {
	rest = following(a, continued, rest)
	if a.QuotaUsedUp == nil {
		return rest
	}
	r := s.runAccounts
	r.refresh(ctx)
	s.accountHistory(ctx, r)
	c := attemptCandidate(a)
	key := accountKey{c.Harness, c.Account}
	now := time.Now()
	since := r.exhausted[key].since
	until := a.QuotaUsedUp.ResetsAt
	if until.IsZero() {
		until = now.Add(time.Hour)
	}
	if since.IsZero() || !r.exhausted[key].until.After(now) {
		since = now
	}
	if until.After(now) {
		r.exhausted[key] = quotaExhaustion{since, now, until}
	}
	if _, ok := s.agents[c.Harness].(agent.AccountCLI); !ok {
		return rest
	}
	if giveWay(a) && (c.Account != "" || r.hasRegistered(c.Harness)) {
		// A reset can arrive mid-run. Keep quota retries finite for each model
		// while leaving the other declared models in the queue.
		if r.quotaTried == nil {
			r.quotaTried = make(map[workflow.Candidate]bool)
		}
		r.quotaTried[c] = true
		next := r.replacement(ctx, c)
		switchAccount := next != c && !isCompareAgent(s.flow.Step(a.Step))
		var following []workflow.Candidate
		if switchAccount {
			following = append(following, next)
		} else {
			s.offerAccount(ctx, a, c)
		}
		for _, other := range rest {
			if other.Harness == c.Harness {
				// The retry belongs to this model. Only move a remaining
				// model if its own starting account just ran out.
				if other.Account == c.Account {
					other.Account = ""
				}
				if r.quotaTried[other] || switchAccount && other == next {
					continue
				}
			}
			following = append(following, other)
		}
		return following
	}
	s.offerAccount(ctx, a, c)
	return rest
}

func (s *session) offerAccount(ctx context.Context, a *store.Attempt, c workflow.Candidate) {
	r := s.runAccounts
	for _, row := range r.rows {
		if row.CLI != c.Harness || !row.Ready {
			continue
		}
		key := accountKey{row.CLI, row.Alias}
		main := r.exhausted[accountKey{row.CLI, ""}]
		if !main.until.After(time.Now()) || row.Use != "ask" || !r.allowed[key].Before(main.since) {
			continue
		}
		for offered, at := range r.offered {
			if offered.harness == row.CLI && offered.alias != "" && !at.Before(main.since) {
				return
			}
		}
		next := c
		next.Account = row.Alias
		if r.out(next) || !r.available(ctx, next) {
			continue
		}
		a.AccountOffer = &store.AccountOffer{Harness: row.CLI, Account: row.Alias, Message: fmt.Sprintf("Use the Claude Code account %q? After the user agrees, run the next step that uses Claude Code with --account %s.", row.Alias, row.Alias)}
		return
	}
	// Who has one is not asked for another: the notice says which ran out.
	if !r.hasRegistered(c.Harness) && r.offered[accountKey{c.Harness, ""}].IsZero() {
		a.AccountOffer = &store.AccountOffer{Harness: c.Harness, Message: "Do you have another Claude Code account? If so, should Haro use it automatically or ask each time?"}
	}
}

func (r *runAccounts) startDetail(c workflow.Candidate, number int) map[string]any {
	detail := map[string]any{"attempt": number, "harness": c.Harness, "model": c.Model}
	if c.Account != "" {
		detail["account"] = c.Account
		if r.explicit == c.Account {
			detail["account_chosen"] = true
			r.explicit = ""
		}
	}
	return detail
}

func sameAgent(a, b workflow.Candidate) bool {
	a.Account, b.Account = "", ""
	return a == b
}

func (r *runAccounts) selectCandidate(ctx context.Context, c workflow.Candidate) workflow.Candidate {
	if c.Account != "" && !r.available(ctx, c) {
		c.Account = ""
	}
	if r.out(c) {
		if next := r.replacement(ctx, c); next != c {
			return next
		}
		c.Account = ""
	}
	return c
}

func (r *runAccounts) appendWarnings(to []string) []string {
	for _, msg := range r.warnings {
		if !slices.Contains(to, msg) {
			to = append(to, msg)
		}
	}
	return to
}
