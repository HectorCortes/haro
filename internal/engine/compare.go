package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

const (
	comparePrefix = "compare:"
	minCompare    = 2
	maxCompare    = 5
	compareRefs   = "abcde"
)

func isComparisonWorkflow(name string) bool {
	return strings.HasPrefix(name, comparePrefix)
}

func isCompareCandidate(def *workflow.Step) bool {
	return def != nil && def.Compare != nil && def.Compare.Candidate == "" && def.Compare.Original != ""
}

func isCompareCheck(def *workflow.Step) bool {
	return def != nil && def.Compare != nil && def.Compare.Candidate != ""
}

// CompareView is the plan of a comparison.
type CompareView struct {
	*StatusView
	Comparison ComparePlan `json:"comparison"`
}

// ComparePlan is what a comparison will run.
type ComparePlan struct {
	Execution   string      `json:"execution"`
	Step        string      `json:"step"`
	StartCommit string      `json:"start_commit"`
	Checks      []string    `json:"checks"`
	NotChecked  []string    `json:"not_checked"`
	AgentsToRun AgentsToRun `json:"agents_to_run"`
}

// AgentsToRun counts the agent invocations a comparison plans.
type AgentsToRun struct {
	Candidates int `json:"candidates"`
	Judge      int `json:"judge,omitempty"`
	Total      int `json:"total"`
}

// Compare creates a stored comparison of an agent step from its first attempt.
func (e *Engine) Compare(ctx context.Context, originalID, stepID string, agentTexts []string) (*CompareView, error) {
	candidates, err := e.parseCompareAgents(agentTexts)
	if err != nil {
		return nil, err
	}
	s, err := e.load(ctx, originalID)
	if err != nil {
		return nil, err
	}
	if isComparisonWorkflow(s.exec.Workflow) {
		return nil, fail("invalid_argument", "a comparison cannot be compared")
	}
	_, def, err := s.step(stepID)
	if err != nil {
		return nil, err
	}
	switch {
	case def.Type == workflow.Group || def.ForEach != "" || len(def.Steps) > 0:
		return nil, fail("invalid_argument", "step %s repeats its steps for a list and cannot be compared", stepID)
	case def.Type != workflow.Agent:
		return nil, fail("invalid_argument", "step %s is a command step; compare needs an agent step", stepID)
	case def.Item != nil || def.Group != "":
		return nil, fail("invalid_argument", "step %s is repeated for a list and cannot be compared", stepID)
	}
	for _, f := range def.Folders {
		if f.Mode == agent.Write {
			return nil, fail("invalid_argument", "step %s declares a folder to write in (%s); its result would mix with other copies", stepID, f.Path)
		}
	}
	attempts, err := e.st.Attempts(ctx, originalID, stepID)
	if err != nil {
		return nil, err
	}
	if len(attempts) == 0 {
		return nil, fail("invalid_state", "step %s has not run; compare needs a step with a first attempt", stepID)
	}
	events, err := e.st.Events(ctx, originalID)
	if err != nil {
		return nil, err
	}
	startCommit, completed, skipped := compareStart(s.exec.BaseCommit, stepID, events)
	startCommit, err = e.repo.Commit(ctx, startCommit)
	if err != nil {
		return nil, fail("start_unknown", "the start commit of %s in %s is not in this repository: %v", stepID, originalID, err)
	}
	inputs, inputData, err := s.compareStartInputs(ctx, originalID, def, completed, skipped)
	if err != nil {
		return nil, err
	}
	feedbackGiven, err := s.compareAncestorFeedback(ctx, originalID, stepID, events)
	if err != nil {
		return nil, err
	}
	diff, err := e.repo.Patch(ctx, s.exec.BaseCommit, startCommit)
	if err != nil {
		return nil, fail("worktree_failed", "the diff from the base commit to the start commit could not be prepared: %v", err)
	}
	checks, notChecked := compareChecks(s.flow, stepID)
	flow := buildComparisonFlow(s, def, stepID, candidates, checks, notChecked, startCommit, inputs, attempts[0].Feedback, feedbackGiven)
	definition, err := json.Marshal(flow)
	if err != nil {
		return nil, err
	}
	id := strings.ToLower(rand.Text()[:8])
	runDir := e.runDir(id)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return nil, err
	}
	cleanup := func() { _ = os.RemoveAll(runDir) }
	for name, data := range inputData {
		file := filepath.Join(runDir, "inputs", filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			cleanup()
			return nil, err
		}
		if err := os.WriteFile(file, data, 0o600); err != nil {
			cleanup()
			return nil, err
		}
	}
	if diff != "" {
		if err := os.WriteFile(filepath.Join(runDir, "changes.diff"), []byte(diff), 0o600); err != nil {
			cleanup()
			return nil, err
		}
	}
	steps := make([]string, len(flow.Steps))
	for i := range flow.Steps {
		steps[i] = flow.Steps[i].ID
	}
	exec := store.Execution{ID: id, Workflow: comparePrefix + s.exec.Workflow, Definition: string(definition), Task: s.exec.Task,
		BaseCommit: startCommit, HeadCommit: startCommit, Prepared: true}
	if err := e.st.Update(ctx, func(tx *store.Tx) {
		tx.CreateExecution(exec, steps)
		tx.Event(id, "", "comparison_started", map[string]any{"execution": originalID, "step": stepID, "start_commit": startCommit})
	}); err != nil {
		cleanup()
		return nil, err
	}
	opened, err := e.open(ctx, id)
	if err != nil {
		return nil, err
	}
	defer opened.close()
	state, err := opened.view(ctx)
	if err != nil {
		return nil, err
	}
	plan := ComparePlan{Execution: originalID, Step: stepID, StartCommit: startCommit,
		Checks: slices.Clone(checks), NotChecked: slices.Clone(notChecked),
		AgentsToRun: AgentsToRun{Candidates: len(candidates), Total: len(candidates)}}
	return &CompareView{StatusView: state, Comparison: plan}, nil
}

func (e *Engine) parseCompareAgents(texts []string) ([]workflow.Candidate, error) {
	if len(texts) < minCompare || len(texts) > maxCompare {
		return nil, fail("invalid_argument", "compare needs from %d to %d --agent values, found %d", minCompare, maxCompare, len(texts))
	}
	var list []workflow.Candidate
	for _, text := range texts {
		fields := strings.Fields(text)
		if len(fields) < 1 || len(fields) > 3 {
			return nil, fail("invalid_argument", "--agent must be \"<cli> [model] [effort]\", found %q", text)
		}
		c := workflow.Candidate{Harness: fields[0]}
		if len(fields) > 1 {
			c.Model = fields[1]
		}
		if len(fields) > 2 {
			c.Effort = fields[2]
		}
		if err := c.Validate(e.known); err != nil {
			return nil, fail("invalid_argument", "--agent %q: %v", text, err)
		}
		if slices.Contains(list, c) {
			return nil, fail("invalid_argument", "the same candidate is given twice: %q", text)
		}
		list = append(list, c)
	}
	return list, nil
}

type compareEvent struct {
	Attempt int    `json:"attempt"`
	Commit  string `json:"commit"`
	Reason  string `json:"reason"`
}

func compareStart(base, step string, events []store.Event) (string, map[string]int, map[string]string) {
	start := base
	completed := map[string]int{}
	skipped := map[string]string{}
	for _, ev := range events {
		var d compareEvent
		_ = json.Unmarshal(ev.Detail, &d)
		if ev.Type == "attempt_started" && ev.Step == step {
			break
		}
		switch ev.Type {
		case "step_completed":
			if d.Attempt > 0 {
				completed[ev.Step] = d.Attempt
			}
			delete(skipped, ev.Step)
			if d.Commit != "" {
				start = d.Commit
			}
		case "step_reopened", "step_reset":
			delete(completed, ev.Step)
			delete(skipped, ev.Step)
		case "step_skipped":
			delete(completed, ev.Step)
			skipped[ev.Step] = d.Reason
		}
	}
	return start, completed, skipped
}

func (s *session) compareStartInputs(ctx context.Context, originalID string, def *workflow.Step, completed map[string]int, skipped map[string]string) ([]workflow.CompareInput, map[string][]byte, error) {
	inputs := []workflow.CompareInput{}
	data := map[string][]byte{}
	for _, name := range slices.Concat(def.Requires, def.Uses) {
		producer := s.flow.Producer(name)
		if producer == nil {
			return nil, nil, fail("missing_artifact", "the input %s of %s has no producer in the original workflow", name, def.ID)
		}
		if attempt, ok := completed[producer.ID]; ok {
			records, err := s.st.Artifacts(ctx, originalID, producer.ID, attempt)
			if err != nil {
				return nil, nil, err
			}
			var sum string
			for _, rec := range records {
				if rec.Name == name {
					sum = rec.SHA256
					break
				}
			}
			if sum == "" {
				return nil, nil, fail("missing_artifact", "%s had no record of %s before the first attempt of %s", producer.ID, name, def.ID)
			}
			file := filepath.Join(s.runDir(originalID, "artifacts", producer.ID, strconv.Itoa(attempt)), filepath.FromSlash(name))
			content, err := os.ReadFile(file)
			if err != nil {
				return nil, nil, fail("missing_artifact", "the saved input %s cannot be read: %v", name, err)
			}
			got := sha256.Sum256(content)
			if hex.EncodeToString(got[:]) != sum {
				return nil, nil, fail("artifact_changed", "the saved input %s was modified", name)
			}
			data[name] = content
			inputs = append(inputs, workflow.CompareInput{Name: name, Producer: producer.ID})
			continue
		}
		if reason, ok := skipped[producer.ID]; ok && slices.Contains(def.Uses, name) {
			inputs = append(inputs, workflow.CompareInput{Name: name, Producer: producer.ID, Skipped: reason})
			continue
		}
		return nil, nil, fail("missing_artifact", "the input %s was not closed before the first attempt of %s", name, def.ID)
	}
	return inputs, data, nil
}

func compareChecks(flow *workflow.Workflow, step string) (checks, notChecked []string) {
	checks, notChecked = []string{}, []string{}
	for i := range flow.Steps {
		c := &flow.Steps[i]
		if c.Type != workflow.Command || c.ID == step || c.ForEach != "" || len(c.Steps) > 0 || c.Group != "" || c.Item != nil {
			continue
		}
		if !flow.Ancestors(c.ID)[step] {
			continue
		}
		if len(c.DependsOn) == 1 && c.DependsOn[0] == step && len(c.Requires) == 0 && len(c.Uses) == 0 {
			checks = append(checks, c.ID)
		} else {
			notChecked = append(notChecked, c.ID)
		}
	}
	return checks, notChecked
}

func (s *session) compareAncestorFeedback(ctx context.Context, originalID, step string, events []store.Event) ([]workflow.CompareFeedback, error) {
	started := map[string]map[int]bool{}
	for _, ev := range events {
		var d compareEvent
		_ = json.Unmarshal(ev.Detail, &d)
		if ev.Type == "attempt_started" && ev.Step == step {
			break
		}
		if ev.Type == "attempt_started" {
			if started[ev.Step] == nil {
				started[ev.Step] = map[int]bool{}
			}
			started[ev.Step][d.Attempt] = true
		}
	}
	ancestors := s.flow.Ancestors(step)
	var list []workflow.CompareFeedback
	for _, st := range s.steps {
		if !ancestors[st.ID] || len(started[st.ID]) == 0 {
			continue
		}
		attempts, err := s.st.Attempts(ctx, originalID, st.ID)
		if err != nil {
			return nil, err
		}
		var given []string
		for _, a := range attempts {
			if started[st.ID][a.Number] && a.Feedback != "" && !slices.Contains(given, a.Feedback) {
				given = append(given, a.Feedback)
			}
		}
		if len(given) > 0 {
			list = append(list, workflow.CompareFeedback{Step: st.ID, Given: given})
		}
	}
	return list, nil
}

func buildComparisonFlow(original *session, def *workflow.Step, stepID string, candidates []workflow.Candidate, checks, notChecked []string, startCommit string, inputs []workflow.CompareInput, feedback string, feedbackGiven []workflow.CompareFeedback) *workflow.Workflow {
	flow := &workflow.Workflow{Version: workflow.Version, Name: comparePrefix + original.exec.Workflow,
		Description: "Compare " + stepID + " of " + original.exec.Workflow,
		Compare: &workflow.Comparison{Execution: original.exec.ID, Step: stepID, StartCommit: startCommit,
			Checks: checks, NotChecked: notChecked, Inputs: inputs, Feedback: feedback, FeedbackGiven: feedbackGiven}}
	candidateIDs := make([]string, len(candidates))
	for i, c := range candidates {
		ref := string(compareRefs[i])
		id := stepID + "@" + ref
		candidateIDs[i] = id
		flow.Steps = append(flow.Steps, workflow.Step{
			ID: id, Type: workflow.Agent, ReadOnly: true, Agents: []workflow.Candidate{c},
			Instructions: def.Instructions, InstructionsText: def.InstructionsText,
			SkillPaths: slices.Clone(def.SkillPaths), Skills: slices.Clone(def.Skills),
			Produces: slices.Clone(def.Produces), Requires: slices.Clone(def.Requires), Uses: slices.Clone(def.Uses),
			Folders: slices.Clone(def.Folders), TimeoutSeconds: def.TimeoutSeconds,
			Compare: &workflow.CompareStep{Original: def.ID, Ref: ref},
		})
	}
	for _, check := range checks {
		checkDef := original.flow.Step(check)
		for i := range candidates {
			ref := string(compareRefs[i])
			candidateID := candidateIDs[i]
			flow.Steps = append(flow.Steps, workflow.Step{
				ID: check + "@" + ref, Type: workflow.Command, ReadOnly: true, Run: checkDef.Run,
				Env: maps.Clone(checkDef.Env), TimeoutSeconds: checkDef.TimeoutSeconds,
				Produces: slices.Clone(checkDef.Produces), DependsOn: []string{candidateID},
				Compare: &workflow.CompareStep{Original: check, Candidate: candidateID, Ref: ref},
			})
		}
	}
	return flow
}

// ComparisonReport is the comparison part of a report.
type ComparisonReport struct {
	Execution   string          `json:"execution"`
	Step        string          `json:"step"`
	StartCommit string          `json:"start_commit"`
	Checks      []string        `json:"checks"`
	NotChecked  []string        `json:"not_checked"`
	Results     []CompareResult `json:"results"`
}

// CompareResult is one candidate in the report: facts, not a verdict.
type CompareResult struct {
	ID             string `json:"id"`
	Harness        string `json:"harness"`
	Model          string `json:"model,omitempty"`
	RequestedModel string `json:"requested_model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	UsageView
	Checks  map[string]string `json:"checks"`
	LeftOut string            `json:"left_out,omitempty"`
	Patch   string            `json:"patch,omitempty"`
}

func (s *session) comparisonReport(ctx context.Context) (*ComparisonReport, error) {
	c := s.flow.Compare
	if c == nil {
		return nil, nil
	}
	rep := &ComparisonReport{Execution: c.Execution, Step: c.Step, StartCommit: c.StartCommit,
		Checks: slices.Clone(c.Checks), NotChecked: slices.Clone(c.NotChecked), Results: []CompareResult{}}
	checksByCandidate := map[string][]*workflow.Step{}
	for i := range s.flow.Steps {
		def := &s.flow.Steps[i]
		if isCompareCheck(def) {
			checksByCandidate[def.Compare.Candidate] = append(checksByCandidate[def.Compare.Candidate], def)
		}
	}
	events, err := s.st.Events(ctx, s.exec.ID)
	if err != nil {
		return nil, err
	}
	skippedFrom := map[string][2]string{}
	for _, ev := range events {
		if ev.Type != "step_skipped" {
			continue
		}
		var d struct {
			WasStatus string `json:"was_status"`
			WasReason string `json:"was_reason"`
		}
		_ = json.Unmarshal(ev.Detail, &d)
		if d.WasStatus != "" {
			skippedFrom[ev.Step] = [2]string{d.WasStatus, d.WasReason}
		}
	}
	for i := range s.flow.Steps {
		def := &s.flow.Steps[i]
		if !isCompareCandidate(def) {
			continue
		}
		st, _, err := s.step(def.ID)
		if err != nil {
			return nil, err
		}
		attempts, err := s.st.Attempts(ctx, s.exec.ID, def.ID)
		if err != nil {
			return nil, err
		}
		checks := map[string]string{}
		leftOut := ""
		if st.Status == skipped {
			leftOut = st.Reason
		}
		for _, chkDef := range checksByCandidate[def.ID] {
			chkSt, _, err := s.step(chkDef.ID)
			if err != nil {
				return nil, err
			}
			chkAttempts, err := s.st.Attempts(ctx, s.exec.ID, chkDef.ID)
			if err != nil {
				return nil, err
			}
			was := skippedFrom[chkDef.ID]
			checks[chkDef.Compare.Original] = checkOutcome(chkSt, chkAttempts, was[0], was[1])
			if chkSt.Status == skipped && leftOut == "" {
				leftOut = chkSt.Reason
			}
		}
		var total UsageView
		for _, a := range attempts {
			u, _ := attemptUsage(a)
			total.add(u)
		}
		ident := modelIdentity{harness: def.Agents[0].Harness, id: def.Agents[0].Model, effort: def.Agents[0].Effort}
		if len(attempts) > 0 {
			last := attempts[len(attempts)-1]
			ident = identifyAttempt(last)
		}
		res := CompareResult{ID: def.Compare.Ref, Harness: ident.harness, Effort: ident.effort, UsageView: total,
			Checks: checks, LeftOut: leftOut}
		if ident.id != "" {
			if ident.answered {
				res.Model = ident.id
			} else {
				res.RequestedModel = ident.id
			}
		}
		if st.Attempt > 0 {
			patch := filepath.Join(s.evidenceDir(def.ID, st.Attempt), "changes.patch")
			if hasPatch(patch) {
				res.Patch = patch
			}
		}
		rep.Results = append(rep.Results, res)
	}
	return rep, nil
}

func checkOutcome(st *store.Step, attempts []store.Attempt, wasStatus, wasReason string) string {
	if st.Status == skipped {
		switch wasStatus {
		case completed:
			return "passed"
		case failed:
			return failedReason(wasReason)
		case "":
			if len(attempts) > 0 {
				last := attempts[len(attempts)-1]
				switch {
				case last.Status == succeeded:
					return "passed"
				case last.Status == failed && last.Reason == "":
					return "failed"
				case last.Reason != "":
					return failedReason(last.Reason)
				}
			}
		}
	}
	switch st.Status {
	case completed:
		return "passed"
	case failed:
		return failedReason(st.Reason)
	default:
		return st.Status
	}
}

func failedReason(reason string) string {
	if reason == "" || reason == "command_failed" {
		return "failed"
	}
	return reason
}

func hasPatch(file string) bool {
	data, err := os.ReadFile(file)
	return err == nil && len(strings.TrimSpace(string(data))) > 0
}

func (s *session) applyCandidatePatch(ctx context.Context, def *workflow.Step) error {
	candidateID := def.Compare.Candidate
	candidate, _, err := s.step(candidateID)
	if err != nil {
		return err
	}
	if candidate.Status != completed {
		return fail("setup_failed", "the patch of %s is not available because it is %s", candidateID, candidate.Status)
	}
	patch := filepath.Join(s.evidenceDir(candidateID, candidate.Attempt), "changes.patch")
	if !hasPatch(patch) {
		return fail("no_changes", "the candidate %s did not change any files", candidateID)
	}
	if err := s.active().ApplyPatchFile(ctx, patch); err != nil {
		return s.stopped(ctx, fail("setup_failed", "the patch of %s could not be applied in the copy of %s: %v", candidateID, def.ID, err))
	}
	return nil
}
