package engine

import (
	"context"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

// UsageView is what some attempts used. A figure that nobody reported is
// absent, which is not the same as 0.
type UsageView struct {
	Attempts int `json:"attempts"`
	// Duration adds the time each attempt ran. It is not the time elapsed.
	Duration *float64 `json:"duration_seconds,omitempty"`
	// CostUSD is the known total cost: reported by the CLI plus estimated.
	CostUSD *float64 `json:"cost_usd,omitempty"`
	// EstimatedCostUSD is the part of CostUSD that Haro estimated at list price.
	EstimatedCostUSD *float64     `json:"estimated_cost_usd,omitempty"`
	Tokens           agent.Tokens `json:"tokens,omitempty"`
	// Incomplete is absent when every figure is whole.
	Incomplete Incomplete `json:"incomplete,omitzero"`
}

// Incomplete counts, for each figure, the attempts in which it is unknown or
// may be larger.
type Incomplete struct {
	Duration int `json:"duration,omitempty"`
	Cost     int `json:"cost,omitempty"`
	Tokens   int `json:"tokens,omitempty"`
}

// ModelUsage is what a model used. RequestedModel replaces Model when the CLI
// does not say which one answered; without either, the CLI used its default.
type ModelUsage struct {
	Harness        string `json:"harness"`
	Account        string `json:"account,omitempty"`
	Model          string `json:"model,omitempty"`
	RequestedModel string `json:"requested_model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	UsageView
}

// StepUsage is what all the attempts of a step used.
type StepUsage struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	Status string `json:"status"`
	UsageView
	wallTime
	Models          []ModelUsage `json:"models,omitempty"`
	requestedModels map[accountKey][]string
}

// ItemUsage is what all the steps of an item used, also after it was removed
// from its list.
type ItemUsage struct {
	Group string `json:"group"`
	ID    string `json:"id"`
	UsageView
}

// ExecutionUsage is what an execution used, by step and by model. Items adds
// the steps of each item, which are also in Steps.
type ExecutionUsage struct {
	ID     string       `json:"execution_id"`
	Status string       `json:"status"`
	Steps  []StepUsage  `json:"steps"`
	Items  []ItemUsage  `json:"items,omitempty"`
	Models []ModelUsage `json:"models"`
	Total  UsageView    `json:"total"`
	wallTime
	activityTime
}

// UsageSummary is what the answer to a command that ends a step adds if the
// project asks for it. Cancelling an execution has Steps instead of Step.
type UsageSummary struct {
	Step  *StepUsage    `json:"step,omitempty"`
	Steps []StepUsage   `json:"steps,omitempty"`
	Total UsageView     `json:"total"`
	Quota []agent.Quota `json:"quota,omitempty"`
}

func (u *UsageView) add(v UsageView) {
	u.Attempts += v.Attempts
	if u.Duration = plus(u.Duration, v.Duration); u.Duration != nil {
		*u.Duration = math.Round(*u.Duration*1000) / 1000
	}
	u.CostUSD = plus(u.CostUSD, v.CostUSD)
	u.EstimatedCostUSD = plus(u.EstimatedCostUSD, v.EstimatedCostUSD)
	u.Tokens = u.Tokens.Plus(v.Tokens)
	u.Incomplete.Duration += v.Incomplete.Duration
	u.Incomplete.Cost += v.Incomplete.Cost
	u.Incomplete.Tokens += v.Incomplete.Tokens
}

// plus adds two figures that can be unknown. The result is always a new one.
func plus(a, b *float64) *float64 {
	if a == nil && b == nil {
		return nil
	}
	var sum float64
	for _, n := range []*float64{a, b} {
		if n != nil {
			sum += *n
		}
	}
	return &sum
}

func addModel(list []ModelUsage, m ModelUsage) []ModelUsage {
	i := slices.IndexFunc(list, func(o ModelUsage) bool {
		return o.Harness == m.Harness && o.Account == m.Account && o.Model == m.Model && o.RequestedModel == m.RequestedModel && o.Effort == m.Effort
	})
	if i < 0 {
		i = len(list)
		list = append(list, ModelUsage{Harness: m.Harness, Account: m.Account, Model: m.Model, RequestedModel: m.RequestedModel, Effort: m.Effort})
	}
	list[i].add(m.UsageView)
	return list
}

// storedUsage returns what was recorded for an attempt. Earlier versions
// stored 0 for a cost that was not reported, and nothing else about an
// attempt that was stopped.
func storedUsage(a store.Attempt) *store.Usage {
	if a.Usage != nil {
		return a.Usage
	}
	stopped := a.Status == running || a.Status == cancelled || a.Status == interrupted || a.Reason == "timeout"
	return &store.Usage{CostReported: a.CostUSD > 0, Partial: stopped}
}

// attemptCosts returns the cost the CLI reported and the part that Haro
// estimated at list price, for an attempt and its stored usage.
func attemptCosts(a store.Attempt, known *store.Usage) (reported, estimated *float64) {
	if known.CostReported {
		reported = &a.CostUSD
	}
	return reported, known.EstimatedCostUSD
}

// attemptUsage returns what an attempt used, in total and by model.
func attemptUsage(a store.Attempt) (UsageView, []ModelUsage) {
	v := UsageView{Attempts: 1}
	if attemptProcessDied(a) {
		v.Incomplete.Duration = 1 // its end is when somebody noticed
	} else {
		end := time.Now()
		if a.Status != running {
			end, _ = time.Parse(time.RFC3339Nano, a.EndedAt)
		}
		start, _ := time.Parse(time.RFC3339Nano, a.StartedAt)
		seconds := max(0, end.Sub(start).Seconds())
		v.Duration = &seconds
	}
	if a.Harness == "" { // commands use nothing else
		return v, nil
	}
	known := storedUsage(a)
	whole := v // to share the attempt and its duration
	reported, estimated := attemptCosts(a, known)
	v.CostUSD = plus(reported, estimated)
	v.EstimatedCostUSD = estimated
	if v.CostUSD == nil || known.Partial || known.CostPartial {
		v.Incomplete.Cost = 1
	}
	if known.Models == nil || known.Partial {
		v.Incomplete.Tokens = 1
	}
	if known.Models != nil && len(known.Models) == 0 { // the CLI said that it used nothing
		for _, kind := range requiredTokens {
			v.Tokens = v.Tokens.Plus(agent.Tokens{kind: 0})
		}
	}
	var models []ModelUsage
	for _, m := range known.Models {
		one := ModelUsage{Harness: a.Harness, Account: a.Account, Model: m.Model, UsageView: whole}
		if m.Model == "" {
			one.RequestedModel = a.Model
		}
		one.CostUSD = plus(m.CostUSD, m.EstimatedCostUSD)
		one.EstimatedCostUSD = m.EstimatedCostUSD
		one.Tokens = m.Tokens
		if one.CostUSD == nil || known.Partial || known.CostPartial {
			one.Incomplete.Cost = 1
		}
		if known.Partial || slices.ContainsFunc(requiredTokens, func(kind string) bool { _, ok := m.Tokens[kind]; return !ok }) {
			one.Incomplete.Tokens, v.Incomplete.Tokens = 1, 1
		}
		v.Tokens = v.Tokens.Plus(m.Tokens)
		models = append(models, one)
	}
	if len(models) == 0 {
		models = []ModelUsage{{Harness: a.Harness, Account: a.Account, RequestedModel: a.Model, UsageView: v}}
	}
	return v, models
}

// ofThisAttempt takes from the usage of a whole session what the earlier
// attempts of the step and, for author consolidation, its writer recorded.
// What one of them did not record stays in this one. Without the attempts,
// the usage is unknown.
func (s *session) ofThisAttempt(ctx context.Context, a *store.Attempt, session string, models []agent.Usage) (own []agent.Usage, partial bool) {
	if len(models) == 0 || session == "" {
		return models, false
	}
	attempts, err := s.st.Attempts(ctx, s.exec.ID, a.Step)
	if err != nil {
		return nil, true
	}
	attempts = slices.DeleteFunc(attempts, func(b store.Attempt) bool { return b.Number >= a.Number })
	if def := s.flow.Step(a.Step); def != nil && def.Consolidator && s.usesAuthor(def) {
		if writer := s.conflictWriter(def); writer != nil {
			record, err := s.readPartConflict(writer.ID)
			if err != nil || record == nil {
				return nil, true
			}
			written, err := s.st.Attempts(ctx, s.exec.ID, writer.ID)
			if err != nil {
				return nil, true
			}
			attempts = append(attempts, slices.DeleteFunc(written, func(b store.Attempt) bool { return b.Number > record.Attempt })...)
		}
	}
	earlier := agent.Tokens{}
	for _, b := range attempts {
		if b.SessionID != session || b.Harness != a.Harness || b.Account != a.Account || b.Usage == nil {
			continue
		}
		for _, m := range b.Usage.Models {
			for kind, n := range m.Tokens {
				earlier[kind] += n
			}
		}
	}
	own = slices.Clone(models)
	// What a session used is in one entry.
	tokens := agent.Tokens{}
	for kind, n := range own[0].Tokens {
		if n -= earlier[kind]; n < 0 {
			n, partial = 0, true
		}
		tokens[kind] = n
	}
	own[0].Tokens = tokens
	return own, partial
}

// used records what a CLI said that an attempt used, and estimates its cost at
// list price when the adapter knows the prices.
func (s *session) used(ctx context.Context, a *store.Attempt, res agent.Result, stopped bool) {
	u := &store.Usage{CostReported: res.CostUSD != nil, Partial: res.UsagePartial || stopped, Models: res.Usage}
	if res.SessionUsage {
		var below bool
		u.Models, below = s.ofThisAttempt(ctx, a, res.SessionID, res.Usage)
		u.Partial = u.Partial || below
	}
	if res.CostUSD != nil {
		a.CostUSD = *res.CostUSD
	}
	if pricer, ok := s.agents[a.Harness].(agent.Pricer); ok {
		known, total := true, 0.0
		for i := range u.Models {
			m := &u.Models[i]
			model := m.Model
			if model == "" {
				model = a.Model
			}
			price, ok := pricer.Price(model, s.cfg.Prices)
			if !ok {
				known = false
				continue
			}
			cost, ok := price.Cost(m.Tokens)
			if !ok {
				known = false
				continue
			}
			m.EstimatedCostUSD = &cost
			total += cost
			// A request can cost more over a size, and only the total is known.
			input := m.Tokens[agent.InputTokens] + m.Tokens[agent.CacheReadTokens] + m.Tokens[agent.CacheWriteTokens]
			u.CostPartial = u.CostPartial || price.LongRequest > 0 && input > price.LongRequest
		}
		if known && len(u.Models) > 0 {
			u.EstimatedCostUSD = &total
		}
	}
	a.Usage = u
}

// recoverUsage reads what the CLI printed in an attempt whose end nobody
// recorded. Without it, the usage stays unknown.
func (s *session) recoverUsage(ctx context.Context, a *store.Attempt) {
	adapter := s.agents[a.Harness]
	if adapter == nil {
		return
	}
	log, err := os.Open(filepath.Join(s.evidenceDir(a.Step, a.Number), "stdout.log"))
	if err != nil {
		return
	}
	defer func() { _ = log.Close() }()
	parser := adapter.NewParser()
	if noter, ok := parser.(agent.Noter); ok {
		// Only for what it says about the models; nothing is decided now.
		notes := &notes{path: filepath.Join(s.evidenceDir(a.Step, a.Number), notesFile), to: noter}
		notes.read()
	}
	reader := &lines{each: parser.Line}
	_, _ = io.Copy(reader, log)
	reader.flush()
	res := parser.Result()
	if res.SessionUsage {
		a.SessionID = res.SessionID
	}
	if len(res.Models) > 0 {
		a.ModelsUsed = res.Models
	}
	s.used(ctx, a, res, true)
}

// requiredTokens are the kinds without which the tokens of an attempt are
// incomplete. Not every CLI reports the reasoning apart from the output.
var requiredTokens = []string{agent.InputTokens, agent.OutputTokens, agent.CacheReadTokens, agent.CacheWriteTokens}

// Usage returns what an execution has used so far. It counts every attempt,
// however it ended and whatever happened to its step later.
func (e *Engine) Usage(ctx context.Context, id string) (*ExecutionUsage, error) {
	state, err := e.Status(ctx, id)
	if err != nil {
		return nil, err
	}
	timing, err := e.executionTime(ctx, state)
	if err != nil {
		return nil, err
	}
	return e.usage(ctx, state, &timing)
}

func (e *Engine) usage(ctx context.Context, state *StatusView, timing *executionTiming) (*ExecutionUsage, error) {
	u := &ExecutionUsage{ID: state.ID, Status: state.Status, Steps: []StepUsage{}, Models: []ModelUsage{}}
	if timing != nil {
		u.wallTime = timing.wallTime
		u.activityTime = timing.activityTime
	}
	var group string // the steps of its items come after it
	for _, st := range state.Steps {
		if st.Type == workflow.Group {
			group = st.ID
			continue
		}
		attempts, err := e.st.Attempts(ctx, state.ID, st.ID)
		if err != nil {
			return nil, err
		}
		step := StepUsage{ID: st.ID, Type: st.Type, Status: st.Status}
		if timing != nil {
			step.wallTime = timing.stepTime(step)
		}
		for _, a := range attempts {
			v, models := attemptUsage(a)
			if e.cfg.ShowUsage && a.Harness != "" {
				if step.requestedModels == nil {
					step.requestedModels = make(map[accountKey][]string)
				}
				key := accountKey{a.Harness, a.Account}
				step.requestedModels[key] = append(step.requestedModels[key], a.Model)
			}
			step.add(v)
			u.Total.add(v)
			for _, m := range models {
				u.Models = addModel(u.Models, m)
				if timing != nil {
					m.Effort = a.Effort
				}
				step.Models = addModel(step.Models, m)
			}
		}
		u.Steps = append(u.Steps, step)
		if st.Item != "" {
			if n := len(u.Items); n == 0 || u.Items[n-1].Group != group || u.Items[n-1].ID != st.Item {
				u.Items = append(u.Items, ItemUsage{Group: group, ID: st.Item})
			}
			u.Items[len(u.Items)-1].add(step.UsageView)
		}
	}
	return u, nil
}

// stepsUsage returns the usage of some steps that stopped and of the execution
// so far, or nil if there are none or the project does not ask for it.
func (e *Engine) stepsUsage(ctx context.Context, state *StatusView, steps ...string) (*UsageSummary, error) {
	if !e.cfg.ShowUsage || len(steps) == 0 {
		return nil, nil
	}
	u, err := e.usage(ctx, state, nil)
	if err != nil {
		return nil, err
	}
	stopped := slices.DeleteFunc(u.Steps, func(s StepUsage) bool { return s.Attempts == 0 || !slices.Contains(steps, s.ID) })
	if len(stopped) == 0 {
		return nil, nil
	}
	return &UsageSummary{Steps: stopped, Total: u.Total}, nil
}

// stepUsage is stepsUsage for one step.
func (e *Engine) stepUsage(ctx context.Context, state *StatusView, step string) (*UsageSummary, error) {
	u, err := e.stepsUsage(ctx, state, step)
	if u != nil {
		u.Step, u.Steps = &u.Steps[0], nil
	}
	return u, err
}
