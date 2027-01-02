package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/config"
	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/workflow"
)

type DoctorReport struct {
	Status  string        `json:"status"`
	Summary string        `json:"summary"`
	Checks  []DoctorCheck `json:"checks"`
}

type DoctorCheck struct {
	Check  string `json:"check"`
	Name   string `json:"name,omitempty"`
	Status string `json:"status"`
	Found  string `json:"found"`
	Do     string `json:"do,omitempty"`
}

const (
	doctorOK      = "ok"
	doctorWarning = "warning"
	doctorError   = "error"
)

// Doctor checks project readiness without opening or creating Haro state.
func Doctor(ctx context.Context, dir string, agents map[string]agent.Adapter) (*DoctorReport, error) {
	e := &Engine{root: dir, cfg: &config.Config{}, agents: agents}
	checks, flows, knowSteps := e.doctorProject(ctx)
	if ctx.Err() != nil {
		return nil, fail("interrupted", "the doctor check was interrupted")
	}
	names := slices.Sorted(maps.Keys(agents))
	clis := make([]doctorCLI, len(names))
	var pending sync.WaitGroup
	for i, name := range names {
		pending.Go(func() { clis[i] = e.doctorCLI(ctx, name) })
	}
	pending.Wait()
	if ctx.Err() != nil {
		return nil, fail("interrupted", "the doctor check was interrupted")
	}
	byName := make(map[string]*doctorCLI, len(names))
	for i, name := range names {
		byName[name] = &clis[i]
	}
	if knowSteps {
		checks = append(checks, e.doctorSteps(flows, byName)...)
	}
	// The steps of an invalid workflow are not known, and could name any CLI.
	knowAll := knowSteps && !slices.ContainsFunc(checks, func(c DoctorCheck) bool {
		return c.Check == "workflows" && c.Status == doctorError
	})
	for _, cli := range clis {
		check := cli.check
		if knowAll && !cli.used && check.Status != doctorOK {
			check.Status, check.Do = doctorOK, ""
			check.Found += "; no workflow step names it"
		}
		checks = append(checks, check)
	}
	checks = append(checks, doctorAccounts(ctx, agents)...)
	if ctx.Err() != nil {
		return nil, fail("interrupted", "the doctor check was interrupted")
	}
	report := &DoctorReport{Status: doctorOK, Summary: "Haro is ready to work."}
	var problems []string
	for _, state := range []string{doctorError, doctorWarning, doctorOK} {
		count := 0
		for _, check := range checks {
			if check.Status == state {
				report.Checks = append(report.Checks, check)
				count++
			}
		}
		if count > 0 && state != doctorOK {
			if report.Status == doctorOK {
				report.Status = state
			}
			label := state
			if count != 1 {
				label += "s"
			}
			problems = append(problems, fmt.Sprintf("%d %s", count, label))
		}
	}
	switch report.Status {
	case doctorError:
		report.Summary = "Something prevents work: " + strings.Join(problems, ", ") + "."
	case doctorWarning:
		report.Summary = "Haro can work with " + strings.Join(problems, ", ") + "."
	}
	return report, nil
}

// doctorTask bounds the wait even if a command's descendants keep its pipes
// open, or a file read has not returned.
func doctorTask[T any](ctx context.Context, work func() (T, error)) func() (T, error) {
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		value, err := work()
		done <- result{value, err}
	}()
	return func() (T, error) {
		select {
		case r := <-done:
			return r.value, r.err
		default:
		}
		select {
		case r := <-done:
			return r.value, r.err
		case <-ctx.Done():
			var zero T
			return zero, ctx.Err()
		}
	}
}

func (e *Engine) doctorProject(ctx context.Context) ([]DoctorCheck, []*workflow.Workflow, bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	repo := gitrepo.Repo{Dir: e.root}
	rawVersion, err := doctorTask(ctx, func() (string, error) { return repo.Version(ctx) })()
	v := agent.FindVersion(rawVersion)
	git := DoctorCheck{Check: "git", Status: doctorOK, Found: "git " + v}
	switch {
	case errors.Is(err, exec.ErrNotFound):
		git.Status, git.Found, git.Do = doctorError, "Git is missing from PATH.", "Install Git or add it to PATH."
	case err != nil:
		git.Status, git.Found, git.Do = doctorError, "Git did not answer its version check.", "Check that git --version runs."
	case v == "":
		git.Status, git.Found, git.Do = doctorError, "Git did not report its version.", "Check that git --version reports the installed version."
	case !agent.VersionAtLeast(v, "2.36.0"):
		git.Status = doctorWarning
		git.Do = "Update to Git 2.36 or later to continue on existing branches."
	}
	checks := []DoctorCheck{git}
	if git.Status == doctorError {
		return checks, nil, false
	}
	root, err := doctorTask(ctx, func() (string, error) {
		root, err := gitrepo.Root(ctx, repo.Dir)
		if err != nil {
			return "", fail("not_a_repository", "Haro needs a git repository: %v", err)
		}
		return checkoutOf(root)
	})()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return append(checks, DoctorCheck{Check: "repository", Status: doctorError, Found: "Finding the Git checkout took too long.", Do: "Check that git rev-parse --show-toplevel runs in this folder."}), nil, false
		}
		checks = append(checks, DoctorCheck{Check: "repository", Status: doctorError, Found: err.Error(), Do: "Run doctor in a Git checkout or initialize this project with git init."})
		return checks, nil, false
	}
	e.root = root
	projectRepo := gitrepo.Repo{Dir: root}
	commit := doctorTask(ctx, func() (string, error) { return projectRepo.Commit(ctx, "HEAD") })
	identity := doctorTask(ctx, func() (bool, error) { return projectRepo.HasIdentity(ctx), ctx.Err() })
	load := doctorTask(ctx, func() (*config.Config, error) { return loadConfig(root, e.agents) })
	validate := doctorTask(ctx, e.doctorWorkflows)

	repository := DoctorCheck{Check: "repository", Status: doctorOK, Found: root + ", with a commit to start from"}
	if _, err := commit(); err != nil {
		repository.Status, repository.Found, repository.Do = doctorError, root+" has no commit Haro can start from.", "Check HEAD and make an initial commit if needed."
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			repository.Found = "Checking the starting commit took too long."
		}
	}
	id := DoctorCheck{Check: "identity", Status: doctorOK, Found: "Git has an identity to commit with."}
	if ok, _ := identity(); !ok {
		id.Status, id.Found, id.Do = doctorError, "Git could not confirm a commit identity.", "Set Git user.name and user.email and check both author and committer identities."
	}
	cfgCheck := DoctorCheck{Check: "config", Status: doctorOK, Found: ".haro/config.yaml is valid"}
	cfg, cfgErr := load()
	var missingConfig *Error
	if cfgErr != nil {
		cfgCheck.Status, cfgCheck.Found, cfgCheck.Do = doctorError, cfgErr.Error(), "Fix .haro/config.yaml and run doctor again."
		if errors.As(cfgErr, &missingConfig) && missingConfig.Code == "not_initialized" {
			cfgCheck.Do = "Run haro init."
		}
	} else {
		e.cfg = cfg
	}
	checks = append(checks, repository, id, cfgCheck)
	workflows, err := validate()
	switch {
	case err != nil:
		checks = append(checks, DoctorCheck{Check: "workflows", Status: doctorError, Found: err.Error(), Do: "Check .haro/workflows and run doctor again."})
	case len(workflows.checks) > 0:
		checks = append(checks, workflows.checks...)
	case missingConfig == nil || missingConfig.Code != "not_initialized":
		checks = append(checks, DoctorCheck{Check: "workflows", Status: doctorError, Found: "No workflows were found.", Do: "Run haro workflows add feature."})
	}
	if repository.Status == doctorOK && slices.ContainsFunc(workflows.valid, func(w *workflow.Workflow) bool { return parallelWritingScope(w).active() }) {
		links, err := doctorTask(ctx, func() ([]string, error) { return projectRepo.Gitlinks(ctx, "HEAD") })()
		if err == nil && len(links) > 0 {
			for _, flow := range workflows.valid {
				if scope := parallelWritingScope(flow); scope.active() {
					checks = append(checks, DoctorCheck{Check: "parallel", Name: flow.Name, Status: doctorWarning, Found: parallelSubmodules(scope).Message})
				}
			}
		}
	}
	for _, flow := range workflows.valid {
		for _, warning := range flow.ParallelWarnings() {
			checks = append(checks, DoctorCheck{Check: "parallel", Name: flow.Name, Status: doctorWarning, Found: warning})
		}
	}
	return checks, workflows.valid, cfgErr == nil && len(workflows.valid) > 0
}

type doctorWorkflows struct {
	checks []DoctorCheck
	valid  []*workflow.Workflow
}

func (e *Engine) doctorWorkflows() (doctorWorkflows, error) {
	var result doctorWorkflows
	names, err := workflow.List(e.root)
	if err != nil {
		return result, err
	}
	var valid []string
	for _, name := range names {
		w, err := e.Workflow(name)
		if err != nil {
			folder := ".haro/workflows/" + name
			var included *workflow.IncludeError
			if errors.As(err, &included) {
				folder = path.Dir(included.File)
			}
			result.checks = append(result.checks, DoctorCheck{Check: "workflows", Name: name, Status: doctorError, Found: err.Error(), Do: "Fix the workflow in " + folder + "."})
			continue
		}
		result.valid = append(result.valid, w)
		valid = append(valid, name)
	}
	if len(valid) > 0 {
		result.checks = append(result.checks, DoctorCheck{Check: "workflows", Status: doctorOK, Found: "valid: " + strings.Join(valid, ", ")})
	}
	return result, nil
}

type doctorCLI struct {
	check    DoctorCheck
	unusable bool
	used     bool
}

func (e *Engine) doctorCLI(ctx context.Context, name string) doctorCLI {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	check := DoctorCheck{Check: "cli", Name: name, Status: doctorWarning}
	if _, err := exec.LookPath(e.cliBinary(name)); err != nil {
		check.Found = fmt.Sprintf("%q was not found or cannot be executed", e.binary(name))
		check.Do = "Install it, or set harnesses." + name + ".binary in .haro/config.yaml."
		return doctorCLI{check: check, unusable: true}
	}
	examiner, ok := e.agents[name].(agent.Examiner)
	if !ok {
		check.Status, check.Found = doctorOK, "Found; version and sign-in are unknown."
		return doctorCLI{check: check}
	}
	run := func(env map[string]string, args []string, talk func(io.Reader, io.Writer) ([]byte, error)) ([]byte, error) {
		data, err := e.runCLI(ctx, name, e.root, env, args, talk)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return data, err
	}
	c, err := examiner.Examine(agent.CLIQuery{Run: run, Env: e.cfg.Harnesses[name].Env})
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		check.Found, check.Do = "The version check did not answer in time.", "Check that the CLI can start and run doctor again."
	case err != nil:
		check.Found, check.Do = "The CLI failed to report its version.", "Run the CLI with --version and fix the reported problem."
		return doctorCLI{check: check, unusable: true}
	case c.Unusable != "":
		check.Found, check.Do = c.Unusable, c.Do
		if c.SignedIn != nil && !*c.SignedIn {
			check.Found = c.Version + ", " + c.Unusable
		}
	case c.Version == "":
		check.Found, check.Do = "The CLI's version was not understood.", "Check the CLI's --version output."
	default:
		check.Status, check.Found = doctorOK, c.Version+"; it is not known whether it is signed in"
		if c.SignedIn != nil && *c.SignedIn {
			check.Found = c.Version + ", signed in"
		}
	}
	tested := e.agents[name].Versions().Tested
	if err == nil && agent.VersionAtLeast(c.Version, tested) && !agent.VersionAtLeast(tested, c.Version) {
		check.Found += "; not tested yet with this version of Haro (last tested: " + tested + ")"
	}
	return doctorCLI{check: check, unusable: c.Unusable != ""}
}

func (e *Engine) doctorSteps(flows []*workflow.Workflow, clis map[string]*doctorCLI) []DoctorCheck {
	var checks []DoctorCheck
	for _, flow := range flows {
		var blocked, alternatives, unconfigured []string
		for _, step := range flow.All() {
			if step.Type != workflow.Agent || step.From != "" && (step.From != flow.Name || !step.Consolidator) {
				continue
			}
			var names, missingConfig []string
			firstUsable := ""
			if step.Consolidator && len(step.Agents) == 0 {
				continue // the writers' own candidates are checked separately
			}
			for _, candidate := range step.Agents {
				name := candidate.Harness
				names = append(names, name)
				cli := clis[name]
				cli.used = true
				if firstUsable == "" && !cli.unusable {
					firstUsable = name
				}
				if _, ok := e.cfg.Harnesses[name]; !ok && !slices.Contains(missingConfig, name) {
					missingConfig = append(missingConfig, name)
				}
			}
			switch {
			case firstUsable == "":
				blocked = append(blocked, step.ID+": none of its agents can be used ("+strings.Join(names, ", ")+")")
				for _, name := range names {
					clis[name].check.Status = doctorError
				}
			case clis[names[0]].unusable:
				alternatives = append(alternatives, step.ID+": "+names[0]+" cannot be used; "+firstUsable+" is the next alternative")
			}
			if len(missingConfig) > 0 {
				unconfigured = append(unconfigured, step.ID+": no harnesses section for "+strings.Join(missingConfig, ", "))
			}
		}
		path := ".haro/workflows/" + flow.Name + "/workflow.yaml"
		for _, problem := range []struct {
			entries []string
			status  string
			do      string
		}{
			{blocked, doctorError, "Fix one of the listed CLIs or name another agent in " + path + "."},
			{alternatives, doctorWarning, "Fix the first CLI or use the alternative."},
			{unconfigured, doctorWarning, "Add the harness settings, including any permissions, to .haro/config.yaml."},
		} {
			if len(problem.entries) != 0 {
				checks = append(checks, DoctorCheck{Check: "steps", Name: flow.Name, Status: problem.status, Found: strings.Join(problem.entries, "; "), Do: problem.do})
			}
		}
	}
	if len(checks) == 0 {
		checks = append(checks, DoctorCheck{Check: "steps", Status: doctorOK, Found: "No agent step in a valid workflow is blocked, needs an alternative, or names an unconfigured harness."})
	}
	return checks
}
