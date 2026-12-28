package engine

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

// StatsView is how models performed in the stored executions of a project.
type StatsView struct {
	Executions int             `json:"executions"`
	Workflows  []WorkflowStats `json:"workflows"`
}

// WorkflowStats groups the steps of one stored workflow.
type WorkflowStats struct {
	Workflow   string      `json:"workflow"`
	Executions int         `json:"executions"`
	Steps      []StepStats `json:"steps"`
}

// StepStats groups the models of one step, under its base name.
type StepStats struct {
	Step   string       `json:"step"`
	Models []ModelStats `json:"models"`
}

// ModelStats is how one model behaved in one step of a workflow.
type ModelStats struct {
	Harness        string         `json:"harness"`
	Model          string         `json:"model,omitempty"`
	RequestedModel string         `json:"requested_model,omitempty"`
	Effort         string         `json:"effort,omitempty"`
	Attempts       int            `json:"attempts"`
	Ended          map[string]int `json:"ended"`
	Rounds         Rounds         `json:"rounds,omitzero"`
	Corrections    int            `json:"corrections,omitempty"`
	Usage          UsageView      `json:"usage"`
	PerWork        *PerWork       `json:"per_work,omitempty"`
	Open           int            `json:"open,omitempty"`
}

// Rounds counts the closed rounds of a model.
type Rounds struct {
	FirstTry     int `json:"first_try,omitempty"`
	AfterRepeats int `json:"after_repeats,omitempty"`
	Redone       int `json:"redone,omitempty"`
}

func (r Rounds) IsZero() bool {
	return r.FirstTry == 0 && r.AfterRepeats == 0 && r.Redone == 0
}

// PerWork is what each piece of accepted work took on average.
type PerWork struct {
	Works            int          `json:"works"`
	Duration         *float64     `json:"duration_seconds,omitempty"`
	CostUSD          *float64     `json:"cost_usd,omitempty"`
	EstimatedCostUSD *float64     `json:"estimated_cost_usd,omitempty"`
	Tokens           agent.Tokens `json:"tokens,omitempty"`
	Incomplete       Incomplete   `json:"incomplete,omitzero"`
}

type modelKey struct {
	harness, id, effort string
}

type modelIdentity struct {
	harness, id, effort string
	answered            bool
}

func (m modelIdentity) key() modelKey {
	return modelKey{m.harness, m.id, m.effort}
}

type modelAccum struct {
	harness     string
	id          string
	effort      string
	answered    bool
	attempts    int
	ended       map[string]int
	rounds      Rounds
	corrections int
	usage       UsageView
	open        int
}

type workflowAccum struct {
	executions int
	hasAgent   bool
	steps      map[string]map[modelKey]*modelAccum
}

func (w *workflowAccum) row(step string, m modelIdentity) *modelAccum {
	rows := w.steps[step]
	if rows == nil {
		rows = map[modelKey]*modelAccum{}
		w.steps[step] = rows
	}
	k := m.key()
	row := rows[k]
	if row == nil {
		row = &modelAccum{harness: m.harness, id: m.id, effort: m.effort, ended: map[string]int{}}
		rows[k] = row
	}
	row.answered = row.answered || m.answered
	return row
}

// Stats returns how each model performed in the stored executions.
func (e *Engine) Stats(ctx context.Context, workflowName string) (*StatsView, error) {
	executions, err := e.st.Executions(ctx)
	if err != nil {
		return nil, err
	}
	view := &StatsView{Workflows: []WorkflowStats{}}
	workflows := map[string]*workflowAccum{}
	for _, exec := range executions {
		if workflowName != "" && exec.Workflow != workflowName {
			continue
		}
		view.Executions++
		wf := workflows[exec.Workflow]
		if wf == nil {
			wf = &workflowAccum{steps: map[string]map[modelKey]*modelAccum{}}
			workflows[exec.Workflow] = wf
		}
		wf.executions++
		if err := e.collectStatsExecution(ctx, exec, wf); err != nil {
			return nil, err
		}
	}
	names := make([]string, 0, len(workflows))
	for name, wf := range workflows {
		if wf.hasAgent {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		wf := workflows[name]
		section := WorkflowStats{Workflow: name, Executions: wf.executions, Steps: []StepStats{}}
		steps := make([]string, 0, len(wf.steps))
		for step := range wf.steps {
			steps = append(steps, step)
		}
		sort.Strings(steps)
		for _, step := range steps {
			rows := wf.steps[step]
			models := make([]ModelStats, 0, len(rows))
			for _, row := range rows {
				models = append(models, row.view())
			}
			sort.Slice(models, func(i, j int) bool {
				a, b := models[i], models[j]
				if a.Harness != b.Harness {
					return a.Harness < b.Harness
				}
				aid, bid := a.Model, b.Model
				if aid == "" {
					aid = a.RequestedModel
				}
				if bid == "" {
					bid = b.RequestedModel
				}
				if aid != bid {
					return aid < bid
				}
				return a.Effort < b.Effort
			})
			section.Steps = append(section.Steps, StepStats{Step: step, Models: models})
		}
		view.Workflows = append(view.Workflows, section)
	}
	return view, nil
}

func (r *modelAccum) view() ModelStats {
	m := ModelStats{
		Harness:     r.harness,
		Effort:      r.effort,
		Attempts:    r.attempts,
		Ended:       r.ended,
		Rounds:      r.rounds,
		Corrections: r.corrections,
		Usage:       r.usage,
		Open:        r.open,
	}
	if r.id != "" {
		if r.answered {
			m.Model = r.id
		} else {
			m.RequestedModel = r.id
		}
	}
	works := r.rounds.FirstTry + r.rounds.AfterRepeats + r.corrections
	if works > 0 {
		m.PerWork = perWork(r.usage, works)
	}
	return m
}

func perWork(u UsageView, works int) *PerWork {
	p := &PerWork{Works: works, Incomplete: u.Incomplete}
	n := float64(works)
	if u.Duration != nil {
		v := rounded(*u.Duration/n, 3)
		p.Duration = &v
	}
	if u.CostUSD != nil {
		v := rounded(*u.CostUSD/n, 6)
		p.CostUSD = &v
	}
	if u.EstimatedCostUSD != nil {
		v := rounded(*u.EstimatedCostUSD/n, 6)
		p.EstimatedCostUSD = &v
	}
	if len(u.Tokens) > 0 {
		tokens := agent.Tokens{}
		for kind, count := range u.Tokens {
			tokens[kind] = int64(math.Round(float64(count) / n))
		}
		p.Tokens = tokens
	}
	return p
}

func rounded(v float64, places int) float64 {
	scale := math.Pow10(places)
	return math.Round(v*scale) / scale
}

func (e *Engine) collectStatsExecution(ctx context.Context, exec store.Execution, wf *workflowAccum) error {
	flow := &workflow.Workflow{}
	if err := json.Unmarshal([]byte(exec.Definition), flow); err != nil {
		return err
	}
	steps, err := e.st.Steps(ctx, exec.ID)
	if err != nil {
		return err
	}
	var created []workflow.Repetition
	for _, st := range steps {
		if st.Item != nil {
			created = append(created, workflow.Repetition{ID: st.ID, Item: st.Item})
		}
	}
	flow.Repeat(created)
	if !hasAgentStep(flow) {
		return nil
	}
	wf.hasAgent = true
	attempts := map[string]map[int]store.Attempt{}
	for _, st := range steps {
		list, err := e.st.Attempts(ctx, exec.ID, st.ID)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			continue
		}
		byNumber := map[int]store.Attempt{}
		for _, a := range list {
			byNumber[a.Number] = a
		}
		attempts[st.ID] = byNumber
	}
	events, err := e.st.Events(ctx, exec.ID)
	if err != nil {
		return err
	}
	replayed := newReplay(flow, attempts)
	replayed.run(events)
	for _, st := range steps {
		def := flow.Step(st.ID)
		if def == nil {
			continue
		}
		state := replayed.states[st.ID]
		included := st.Status == completed || st.Status == skipped
		if state != nil {
			included = included || state.wasClosed || state.wasSkipped || state.madeCorrection
		}
		byNumber := attempts[st.ID]
		numbers := make([]int, 0, len(byNumber))
		for n := range byNumber {
			numbers = append(numbers, n)
		}
		sort.Ints(numbers)
		for _, n := range numbers {
			a := byNumber[n]
			if a.Harness == "" {
				continue
			}
			row := wf.row(baseStep(st.ID), identifyAttempt(a))
			row.attempts++
			row.ended[attemptOutcome(a)]++
			if included {
				u, _ := attemptUsage(a)
				row.usage.add(u)
			} else {
				row.open++
			}
		}
	}
	for _, state := range replayed.states {
		for _, round := range state.closed {
			row := wf.row(round.base, round.ident)
			switch round.class {
			case classFirstTry:
				row.rounds.FirstTry++
			case classAfterRepeats:
				row.rounds.AfterRepeats++
			case classRedone:
				row.rounds.Redone++
			}
		}
	}
	for _, correction := range replayed.corrections {
		row := wf.row(correction.base, correction.ident)
		row.corrections++
	}
	return nil
}

func hasAgentStep(flow *workflow.Workflow) bool {
	for _, step := range flow.All() {
		if step.Type == workflow.Agent {
			return true
		}
	}
	return false
}

func baseStep(id string) string {
	base, _, _ := strings.Cut(id, "@")
	return base
}

func attemptOutcome(a store.Attempt) string {
	if a.Reason != "" {
		return a.Reason
	}
	return a.Status
}

func identifyAttempt(a store.Attempt) modelIdentity {
	answered := map[string]bool{}
	for _, id := range a.ModelsUsed {
		if id != "" {
			answered[id] = true
		}
	}
	if a.Usage != nil {
		for _, m := range a.Usage.Models {
			if m.Model != "" {
				answered[m.Model] = true
			}
		}
	}
	id, used := "", false
	switch {
	case a.Model != "" && answered[a.Model]:
		id, used = a.Model, true
	case len(answered) == 1:
		for m := range answered {
			id = m
		}
		used = true
	case a.Model != "":
		id = a.Model
	}
	return modelIdentity{harness: a.Harness, id: id, effort: a.Effort, answered: used}
}

const (
	classFirstTry     = "first_try"
	classAfterRepeats = "after_repeats"
	classRedone       = "redone"
)

type closedRound struct {
	base  string
	ident modelIdentity
	class string
}

type correctionRecord struct {
	base  string
	ident modelIdentity
}

type statsRound struct {
	attempts  []int
	corrected bool
}

type stepState struct {
	id             string
	status         string
	current        *statsRound
	standing       *closedRound
	closed         []*closedRound
	lastStarted    int
	lastAttempt    int
	lastStatus     string
	lastReason     string
	wasClosed      bool
	wasSkipped     bool
	madeCorrection bool
}

func (st *stepState) round() *statsRound {
	if st.current == nil {
		st.current = &statsRound{}
	}
	return st.current
}

type statsEvent struct {
	Attempt int          `json:"attempt"`
	Reason  string       `json:"reason"`
	Items   *ItemChanges `json:"items"`
}

type replay struct {
	flow             *workflow.Workflow
	states           map[string]*stepState
	identities       map[string]map[int]modelIdentity
	attempts         map[string]map[int]store.Attempt
	ancestors        map[string]map[string]bool
	groupsByProducer map[string][]string
	itemSteps        map[string][]*workflow.Step
	corrections      []correctionRecord
}

func newReplay(flow *workflow.Workflow, attempts map[string]map[int]store.Attempt) *replay {
	r := &replay{
		flow:             flow,
		states:           map[string]*stepState{},
		identities:       map[string]map[int]modelIdentity{},
		attempts:         attempts,
		ancestors:        map[string]map[string]bool{},
		groupsByProducer: map[string][]string{},
		itemSteps:        map[string][]*workflow.Step{},
	}
	for i := range flow.Steps {
		def := &flow.Steps[i]
		r.state(def.ID)
		if def.Group != "" && def.Item != nil {
			r.itemSteps[def.Group] = append(r.itemSteps[def.Group], def)
		}
	}
	for i := range flow.Steps {
		group := &flow.Steps[i]
		if group.ForEach == "" {
			continue
		}
		if producer := flow.Producer(group.ForEach); producer != nil {
			r.groupsByProducer[producer.ID] = append(r.groupsByProducer[producer.ID], group.ID)
		}
	}
	for step, byNumber := range attempts {
		ids := map[int]modelIdentity{}
		for number, a := range byNumber {
			ids[number] = identifyAttempt(a)
		}
		r.identities[step] = ids
	}
	return r
}

func (r *replay) state(id string) *stepState {
	st := r.states[id]
	if st == nil {
		st = &stepState{id: id, status: pending}
		r.states[id] = st
		r.ancestors[id] = r.flow.Ancestors(id)
	}
	return st
}

func (r *replay) identity(step string, number int) (modelIdentity, bool) {
	byNumber := r.identities[step]
	if byNumber == nil {
		return modelIdentity{}, false
	}
	ident, ok := byNumber[number]
	return ident, ok
}

func (r *replay) attempt(step string, number int) (store.Attempt, bool) {
	byNumber := r.attempts[step]
	if byNumber == nil {
		return store.Attempt{}, false
	}
	a, ok := byNumber[number]
	return a, ok
}

func (r *replay) run(events []store.Event) {
	for _, event := range events {
		var detail statsEvent
		_ = json.Unmarshal(event.Detail, &detail)
		switch {
		case event.Type == "attempt_started":
			r.attemptStarted(event.Step, detail)
		case strings.HasPrefix(event.Type, "attempt_"):
			r.attemptEnded(event.Step, strings.TrimPrefix(event.Type, "attempt_"), detail)
		case event.Type == "step_completed":
			r.stepCompleted(event.Step, detail)
		case event.Type == "step_reopened":
			r.stepReopened(event.Step)
		case event.Type == "step_reset":
			r.stepReset(event.Step)
		case event.Type == "step_skipped":
			r.stepSkipped(event.Step)
		case event.Type == "step_failed":
			r.stepFailed(event.Step)
		case event.Type == "items_updated":
			r.itemsUpdated(event.Step, detail.Items)
		}
	}
}

func (r *replay) attemptStarted(step string, d statsEvent) {
	st := r.state(step)
	number := d.Attempt
	if number == 0 {
		number = st.lastStarted + 1
	}
	st.status = running
	round := st.round()
	if !slices.Contains(round.attempts, number) {
		round.attempts = append(round.attempts, number)
	}
	st.lastStarted = number
	st.lastAttempt = number
	st.lastStatus = running
	st.lastReason = ""
}

func (r *replay) attemptEnded(step, status string, d statsEvent) {
	st := r.state(step)
	number := d.Attempt
	if number == 0 {
		number = st.lastStarted
	}
	if number == 0 {
		number = st.lastAttempt
	}
	st.lastAttempt = number
	st.lastStatus = status
	reason := d.Reason
	if reason == "" {
		if a, ok := r.attempt(step, number); ok {
			reason = a.Reason
		}
	}
	st.lastReason = reason
	switch status {
	case succeeded:
		st.status = awaitingClose
	case running:
		st.status = running
	default:
		st.status = failed
	}
}

func (r *replay) stepCompleted(step string, d statsEvent) {
	st := r.state(step)
	number := d.Attempt
	if number == 0 {
		number = st.lastStarted
	}
	if number == 0 {
		number = st.lastAttempt
	}
	round := st.round()
	if number != 0 && !slices.Contains(round.attempts, number) {
		round.attempts = append(round.attempts, number)
	}
	st.wasClosed = true
	st.status = completed
	st.current = nil
	if number == 0 {
		return
	}
	ident, ok := r.identity(step, number)
	if !ok || ident.harness == "" {
		return
	}
	first := 0
	for _, attempt := range round.attempts {
		id, ok := r.identity(step, attempt)
		if ok && id.key() == ident.key() {
			first = attempt
			break
		}
	}
	class := classAfterRepeats
	if first == number || first == 0 {
		class = classFirstTry
	}
	closed := &closedRound{base: baseStep(step), ident: ident, class: class}
	st.closed = append(st.closed, closed)
	st.standing = closed
}

func (r *replay) stepReopened(step string) {
	st := r.state(step)
	verdict := false
	for id, dependent := range r.states {
		if id == step || !r.ancestors[id][step] {
			continue
		}
		if dependent.status != failed || dependent.lastStatus != failed {
			continue
		}
		a, ok := r.attempt(id, dependent.lastAttempt)
		if !ok || a.Status != failed {
			continue
		}
		switch dependent.lastReason {
		case reportedFailure:
			verdict = true
			r.addCorrection(dependent)
		case "command_failed":
			verdict = true
		}
	}
	if verdict && st.status == completed && st.standing != nil {
		st.standing.class = classRedone
		st.standing = nil
	}
	st.status = pending
	st.current = &statsRound{}
}

func (r *replay) addCorrection(st *stepState) {
	if st.lastAttempt == 0 {
		return
	}
	ident, ok := r.identity(st.id, st.lastAttempt)
	if !ok || ident.harness == "" {
		return
	}
	round := st.round()
	if round.corrected {
		return
	}
	round.corrected = true
	st.madeCorrection = true
	r.corrections = append(r.corrections, correctionRecord{base: baseStep(st.id), ident: ident})
}

func (r *replay) stepReset(step string) {
	st := r.state(step)
	st.status = pending
	st.current = &statsRound{}
}

func (r *replay) stepSkipped(step string) {
	st := r.state(step)
	st.status = skipped
	st.wasSkipped = true
	st.current = nil
}

func (r *replay) stepFailed(step string) {
	r.state(step).status = failed
}

func (r *replay) itemsUpdated(producer string, changes *ItemChanges) {
	if changes == nil {
		return
	}
	for _, group := range r.groupsByProducer[producer] {
		for _, def := range r.itemSteps[group] {
			item := def.Item.ID
			st := r.state(def.ID)
			switch {
			case slices.Contains(changes.Kept, item):
				if st.status == pending && st.standing != nil && (st.current == nil || len(st.current.attempts) == 0) {
					st.status = completed
					st.current = nil
					st.wasClosed = true
				}
			case slices.Contains(changes.Removed, item):
				st.status = skipped
				st.wasSkipped = true
				st.current = nil
			case slices.Contains(changes.Added, item) || slices.Contains(changes.Changed, item):
				st.status = pending
			}
		}
	}
}
