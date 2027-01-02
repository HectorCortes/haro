// Package cli is the command surface of Haro. Every command prints JSON.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/agent/antigravity"
	"github.com/HectorCortes/haro/internal/agent/claude"
	"github.com/HectorCortes/haro/internal/agent/codex"
	"github.com/HectorCortes/haro/internal/agent/opencode"
	"github.com/HectorCortes/haro/internal/engine"
	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/process"
	"github.com/HectorCortes/haro/internal/project"
	"github.com/HectorCortes/haro/internal/statefile"
)

// agents lists the supported CLIs. Supporting another one means adding it here.
var agents = map[string]agent.Adapter{
	"antigravity": antigravity.Adapter{},
	"claude":      claude.Adapter{},
	"codex":       codex.Adapter{},
	"opencode":    opencode.Adapter{},
}

const usage = `haro runs development workflows with agent CLIs.

  haro init
  haro doctor                                  check whether Haro can work in this project
  haro account
  haro account add <cli> <alias> [--use automatic|ask]
  haro account remove <cli> <alias>
  haro guide                                   how an orchestrator drives haro
  haro workflows list
  haro workflows describe <workflow>
  haro workflows add <workflow>                add an included workflow: complete or feature
  haro run <workflow> [--task T | --task-file F] [--branch B] [--base REF] [--since REF]
  haro compare <execution> <step> --agent "<cli> [model] [effort]"... [--judge "<cli> [model] [effort]"]
  haro status [<execution>]
  haro steps next <execution>
  haro step run <execution> <step> [--harness H] [--model M] [--effort E] [--account ALIAS|main]
                [--feedback T | --feedback-file F] [--accept-changes] [--detach]
  haro step wait <execution> <step>... [--timeout SECONDS|5m]
  haro step complete <execution> <step> [--message T] [--accept-changes]
  haro step reopen <execution> <step> (--feedback T | --feedback-file F) [--cascade]
  haro step skip <execution> <step> --reason T
  haro step allow <execution> <step> [--path FOLDER] [--access read|write] [--command TEXT]   approve access or grant one consolidation attempt
  haro step cancel <execution> <step>
  haro step output <execution> <step>
  haro cancel <execution>
  haro resume <execution>
  haro report <execution>
  haro usage <execution>                       cost, tokens and time, per step and per model
  haro quota                                   percentage of account quota used by each CLI
  haro stats [--workflow <name>]               model reliability, work and cost per step
  haro version
`

// App runs commands.
type App struct {
	Dir            string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Version        string
}

type command struct {
	name  string
	args  []string // names of the positional arguments
	flags func(*flag.FlagSet)
	// reads marks commands an agent may use while it runs a step.
	reads      bool
	wait       *seconds
	standalone func(context.Context, []string) (any, error)
	run        func(context.Context, *engine.Engine, []string) (any, error)
}

func usageError(format string, args ...any) error {
	return &engine.Error{Code: "invalid_argument", Message: fmt.Sprintf(format, args...)}
}

// Run executes one command and returns the exit code.
func (a *App) Run(ctx context.Context, args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, _ = io.WriteString(a.Stdout, usage)
		return 0
	}
	if len(args) == 1 && args[0] == "guide" {
		_, _ = io.WriteString(a.Stdout, project.Guide)
		return 0
	}
	if len(args) == 3 && args[0] == "hook" { // run by the agent CLIs, not by people
		if h, ok := agents[args[1]].(agent.Hooker); ok {
			if input, err := io.ReadAll(a.Stdin); err == nil {
				_, _ = a.Stdout.Write(h.Hook(args[2], input))
			}
			return 0
		}
	}
	out, err := a.dispatch(ctx, args)
	if errors.Is(err, flag.ErrHelp) {
		_, _ = io.WriteString(a.Stdout, help(args))
		return 0
	}
	code := 0
	if err != nil {
		var known *engine.Error
		if !errors.As(err, &known) {
			known = &engine.Error{Code: "internal", Message: err.Error()}
		}
		out, code = map[string]any{"error": known}, 1
	} else if report, ok := out.(*engine.DoctorReport); ok && report.Status == "error" {
		code = 1
	}
	enc := json.NewEncoder(a.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out)
	return code
}

// help returns the lines of the usage about a command, or about the ones that
// begin like it, and all of it if there are none.
func help(args []string) string {
	for n := min(len(args), 2); n > 0; n-- {
		var found strings.Builder
		matches := false
		for line := range strings.Lines(usage) {
			if words := strings.Fields(line); strings.HasPrefix(line, "  haro ") {
				matches = len(words) > n && slices.Equal(words[1:n+1], args[:n])
			}
			if matches {
				found.WriteString(line)
			}
		}
		if found.Len() > 0 {
			return found.String()
		}
	}
	return usage
}

func (a *App) dispatch(ctx context.Context, args []string) (any, error) {
	switch strings.Join(args, " ") {
	case "init":
		return a.init(ctx)
	case "version", "--version":
		return map[string]string{"version": a.Version}, nil
	}
	for _, c := range a.commands(args) {
		words := strings.Fields(c.name)
		if len(args) < len(words) || strings.Join(args[:len(words)], " ") != c.name {
			continue
		}
		positional, err := parse(c, args[len(words):])
		if errors.Is(err, flag.ErrHelp) {
			return nil, err
		}
		if step := os.Getenv("HARO_STEP"); step != "" && (!c.reads || os.Getenv("HARO_COMPARE") != "") {
			return nil, &engine.Error{Code: "inside_step", Message: "an agent running step " + step + " cannot run haro commands here"}
		}
		if err != nil {
			return nil, err
		}
		if c.standalone != nil {
			return c.standalone(ctx, positional)
		}
		var e *engine.Engine
		if c.wait == nil {
			e, err = engine.Open(ctx, a.Dir, agents)
		} else {
			start := time.Now()
			e, err = engine.OpenWaiting(ctx, a.Dir, agents, time.Duration(*c.wait))
			*c.wait -= seconds(time.Since(start))
		}
		if err != nil {
			return nil, err
		}
		defer e.Close()
		return c.run(ctx, e, positional)
	}
	if last := args[len(args)-1]; last == "--help" || last == "-h" { // haro step --help
		return nil, flag.ErrHelp
	}
	return nil, &engine.Error{Code: "unknown_command", Message: fmt.Sprintf("unknown command %q; see 'haro help'", strings.Join(args, " "))}
}

// parse accepts flags before, between and after the positional arguments.
func parse(c command, args []string) ([]string, error) {
	fs := flag.NewFlagSet(c.name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if c.flags != nil {
		c.flags(fs)
	}
	var positional []string
	for len(args) > 0 {
		if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
			return nil, err
		} else if err != nil {
			return nil, usageError("%s: %v", c.name, err)
		}
		if args = fs.Args(); len(args) > 0 {
			positional, args = append(positional, args[0]), args[1:]
		}
	}
	optional := 0
	for _, name := range c.args {
		if strings.HasPrefix(name, "[") {
			optional++
		}
	}
	maxArgs := len(c.args)
	if len(c.args) > 0 && strings.HasSuffix(c.args[len(c.args)-1], "...") {
		maxArgs = -1 // the last argument takes the rest, one or more
	}
	if maxArgs >= 0 && len(positional) > maxArgs || len(positional) < len(c.args)-optional {
		return nil, usageError("usage: haro %s %s", c.name, strings.Join(c.args, " "))
	}
	return positional, nil
}

func (a *App) init(ctx context.Context) (any, error) {
	root, err := gitrepo.Root(ctx, a.Dir)
	if err != nil {
		return nil, &engine.Error{Code: "not_a_repository", Message: "Haro needs a git repository: run 'git init' first"}
	}
	created, err := project.Init(root)
	if err != nil {
		return nil, err
	}
	return map[string]any{"project": root, "created": created,
		"next": []string{"review .haro/config.yaml, especially the permissions", "commit .haro", "haro guide"}}, nil
}

func addWorkflow(root, name string) (any, error) {
	dir := ".haro/workflows/" + name
	created, err := project.AddWorkflow(root, name)
	switch {
	case errors.Is(err, project.ErrNotIncluded):
		return nil, &engine.Error{Code: "workflow_not_included", Message: fmt.Sprintf("%q is not included in Haro; these are: %s", name, strings.Join(project.Included(), ", "))}
	case errors.Is(err, project.ErrExists):
		return nil, &engine.Error{Code: "workflow_exists", Message: dir + " already exists and was not changed"}
	case err != nil:
		return nil, err
	}
	return map[string]any{"workflow": name, "project": root, "created": created,
		"next": []string{"review " + dir + "/workflow.yaml: its agents, and the commented steps for the tests of the project", "commit " + dir, "haro workflows describe " + name}}, nil
}

func (a *App) commands(all []string) []command {
	var task, taskFile, branch, base, feedback, feedbackFile, reason, message, folder, access, approved, statsWorkflow, startedFile string
	var since string
	var accountUse *string
	var compareAgents, compareJudge stringList
	var accept bool
	var opts engine.RunOptions
	var detach, cascade bool
	timeout := seconds(5 * time.Minute)
	stepArgs := []string{"<execution>", "<step>"}
	feedbackFlags := func(fs *flag.FlagSet) {
		fs.StringVar(&feedback, "feedback", "", "")
		fs.StringVar(&feedbackFile, "feedback-file", "", "")
	}
	return []command{
		{name: "doctor", standalone: func(ctx context.Context, _ []string) (any, error) {
			return engine.Doctor(ctx, a.Dir, agents)
		}},
		{name: "account add", args: []string{"<cli>", "<alias>"}, flags: func(fs *flag.FlagSet) {
			fs.Func("use", "use the account automatically or ask", func(value string) error {
				accountUse = &value
				return nil
			})
		}, standalone: func(ctx context.Context, p []string) (any, error) {
			accounts, err := engine.LocalAccounts(agents)
			if err != nil {
				return nil, err
			}
			return accounts.Add(ctx, p[0], p[1], accountUse)
		}},
		{name: "account remove", args: []string{"<cli>", "<alias>"}, standalone: func(ctx context.Context, p []string) (any, error) {
			accounts, err := engine.LocalAccounts(agents)
			if err != nil {
				return nil, err
			}
			return accounts.Remove(ctx, p[0], p[1])
		}},
		{name: "account", standalone: func(ctx context.Context, _ []string) (any, error) {
			accounts, err := engine.LocalAccounts(agents)
			if err != nil {
				return nil, err
			}
			return accounts.List(ctx)
		}},
		{name: "workflows list", reads: true, run: func(_ context.Context, e *engine.Engine, _ []string) (any, error) {
			list, err := e.Workflows()
			return map[string]any{"workflows": list}, err
		}},
		{name: "workflows describe", args: []string{"<workflow>"}, reads: true, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			return e.DescribeWorkflow(ctx, p[0])
		}},
		{name: "workflows add", args: []string{"<workflow>"}, run: func(_ context.Context, e *engine.Engine, p []string) (any, error) {
			return addWorkflow(e.Root(), p[0])
		}},
		{name: "run", args: []string{"<workflow>"}, flags: func(fs *flag.FlagSet) {
			fs.StringVar(&task, "task", "", "")
			fs.StringVar(&taskFile, "task-file", "", "")
			fs.StringVar(&branch, "branch", "", "")
			fs.StringVar(&base, "base", "", "")
			fs.StringVar(&since, "since", "", "show agents the changes since this ref diverged from the starting commit")
		}, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			text, err := a.text("task", task, taskFile)
			if err != nil {
				return nil, err
			}
			return e.Start(ctx, engine.StartOptions{Workflow: p[0], Task: text, Branch: branch, Base: base, Since: since})
		}},
		{name: "compare", args: []string{"<execution>", "<step>"}, flags: func(fs *flag.FlagSet) {
			fs.Var(&compareAgents, "agent", "")
			fs.Var(&compareJudge, "judge", "")
		}, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			return e.Compare(ctx, p[0], p[1], compareAgents, compareJudge)
		}},
		{name: "status", args: []string{"[<execution>]"}, reads: true, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			if len(p) == 0 {
				list, err := e.Executions(ctx)
				return map[string]any{"executions": list}, err
			}
			return e.Status(ctx, p[0])
		}},
		{name: "steps next", args: []string{"<execution>"}, reads: true, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			v, err := e.Status(ctx, p[0])
			if err != nil {
				return nil, err
			}
			answer := map[string]any{"execution_id": v.ID, "status": v.Status, "ready": v.Ready, "next": v.Next}
			if len(v.StillWithoutQuota) > 0 {
				answer["still_without_quota"] = v.StillWithoutQuota
			}
			if v.NextNote != "" {
				answer["note"] = v.NextNote
			}
			return answer, nil
		}},
		{name: "step run", args: stepArgs, flags: func(fs *flag.FlagSet) {
			feedbackFlags(fs)
			fs.StringVar(&opts.Harness, "harness", "", "")
			fs.StringVar(&opts.Model, "model", "", "")
			fs.StringVar(&opts.Effort, "effort", "", "")
			fs.StringVar(&opts.Account, "account", "", "")
			fs.BoolVar(&opts.AcceptChanges, "accept-changes", false, "")
			fs.BoolVar(&detach, "detach", false, "")
			fs.StringVar(&startedFile, "started-file", "", "") // only for detach
		}, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			text, err := a.text("feedback", feedback, feedbackFile)
			if err != nil {
				return nil, err
			}
			opts.Feedback = text
			if detach {
				return a.detach(ctx, e, p[0], p[1], opts)
			}
			if startedFile != "" {
				opts.Started = func(attempt int) { writeStarted(startedFile, attempt) }
			}
			return e.RunStep(ctx, p[0], p[1], opts)
		}},
		{name: "step wait", args: []string{"<execution>", "<step>..."}, reads: true, wait: &timeout, flags: func(fs *flag.FlagSet) {
			fs.Var(&timeout, "timeout", "")
		}, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			return e.WaitStep(ctx, p[0], p[1:], time.Duration(timeout))
		}},
		{name: "step complete", args: stepArgs, flags: func(fs *flag.FlagSet) {
			fs.StringVar(&message, "message", "", "")
			fs.BoolVar(&accept, "accept-changes", false, "")
		}, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			return e.CompleteStep(ctx, p[0], p[1], message, accept)
		}},
		{name: "step reopen", args: stepArgs, flags: func(fs *flag.FlagSet) {
			feedbackFlags(fs)
			fs.BoolVar(&cascade, "cascade", false, "")
		}, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			text, err := a.text("feedback", feedback, feedbackFile)
			if err != nil {
				return nil, err
			}
			return e.Reopen(ctx, p[0], p[1], text, cascade)
		}},
		{name: "step skip", args: stepArgs, flags: func(fs *flag.FlagSet) {
			fs.StringVar(&reason, "reason", "", "")
		}, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			return e.Skip(ctx, p[0], p[1], reason)
		}},
		{name: "step allow", args: stepArgs, flags: func(fs *flag.FlagSet) {
			fs.StringVar(&folder, "path", "", "")
			fs.StringVar(&access, "access", "", "")
			fs.StringVar(&approved, "command", "", "")
		}, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			return e.Allow(ctx, p[0], p[1], folder, approved, access)
		}},
		{name: "step cancel", args: stepArgs, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			return e.CancelStep(ctx, p[0], p[1])
		}},
		{name: "step output", args: stepArgs, reads: true, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			list, err := e.StepOutput(ctx, p[0], p[1])
			return map[string]any{"step": p[1], "attempts": list}, err
		}},
		{name: "cancel", args: []string{"<execution>"}, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			return e.Cancel(ctx, p[0])
		}},
		{name: "resume", args: []string{"<execution>"}, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			return e.Resume(ctx, p[0])
		}},
		{name: "report", args: []string{"<execution>"}, reads: true, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			return e.Report(ctx, p[0])
		}},
		{name: "usage", args: []string{"<execution>"}, reads: true, run: func(ctx context.Context, e *engine.Engine, p []string) (any, error) {
			return e.Usage(ctx, p[0])
		}},
		{name: "quota", run: func(ctx context.Context, e *engine.Engine, _ []string) (any, error) {
			return map[string]any{"clis": e.Quota(ctx)}, nil
		}},
		{name: "stats", flags: func(fs *flag.FlagSet) {
			fs.StringVar(&statsWorkflow, "workflow", "", "")
		}, reads: true, run: func(ctx context.Context, e *engine.Engine, _ []string) (any, error) {
			return e.Stats(ctx, statsWorkflow)
		}},
	}
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ", ") }

func (s *stringList) Set(value string) error { *s = append(*s, value); return nil }

// seconds is a time given as a number of seconds or with units, such as 5m.
type seconds time.Duration

func (s *seconds) String() string { return time.Duration(*s).String() }

func (s *seconds) Set(text string) error {
	if n, err := strconv.Atoi(text); err == nil {
		text = fmt.Sprintf("%ds", n)
	}
	d, err := time.ParseDuration(text)
	if err != nil {
		return errors.New("use a number of seconds, or a time such as 90s or 5m")
	}
	*s = seconds(d)
	return nil
}

const maxText = 256 * 1024

// text reads a long value from a flag, a file or standard input.
func (a *App) text(name, value, file string) (string, error) {
	if file == "" {
		if len(value) > maxText {
			return "", usageError("%s is larger than %d bytes", name, maxText)
		}
		return value, nil
	}
	if value != "" {
		return "", usageError("use either --%s or --%s-file", name, name)
	}
	in := a.Stdin
	if file != "-" {
		f, err := os.Open(file)
		if err != nil {
			return "", usageError("--%s-file: %v", name, err)
		}
		defer func() { _ = f.Close() }()
		in = f
	}
	data, err := io.ReadAll(io.LimitReader(in, maxText+1))
	if err != nil {
		return "", usageError("--%s-file: %v", name, err)
	}
	if len(data) > maxText {
		return "", usageError("%s is larger than %d bytes", name, maxText)
	}
	return string(data), nil
}

const detachWait = 20 * time.Minute

// detach runs the step in a process that outlives this one, and returns when
// its attempt has started or the run has ended. Another process can start the
// same step meanwhile, so the run itself says which attempt is its own.
func (a *App) detach(ctx context.Context, e *engine.Engine, id, step string, o engine.RunOptions) (any, error) {
	if _, err := e.StepOutput(ctx, id, step); err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	log, err := os.OpenFile(e.LogPath(id)+"."+fmt.Sprint(os.Getpid()), os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() { _ = log.Close(); _ = os.Remove(log.Name()) }()
	started := log.Name() + ".started"
	_ = os.Remove(started)
	defer func() { _ = os.Remove(started) }()
	args := []string{"step", "run", id, step, "--started-file", started, "--harness", o.Harness, "--model", o.Model, "--effort", o.Effort, "--account", o.Account, "--feedback-file", "-",
		fmt.Sprintf("--accept-changes=%t", o.AcceptChanges)}
	cmd := exec.Command(self, args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = a.Dir, log, log
	process.Detach(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	_, writeErr := io.WriteString(stdin, o.Feedback)
	if err := errors.Join(writeErr, stdin.Close()); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	for deadline := time.Now().Add(detachWait); time.Now().Before(deadline); {
		select {
		case <-exited:
			return finishedRun(log)
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		data, err := statefile.Read(started)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		attempts, err := e.StepOutput(ctx, id, step)
		if err != nil {
			return nil, err
		}
		for _, attempt := range attempts {
			if fmt.Sprint(attempt.Number) == string(data) {
				return map[string]any{"step": step, "status": "running", "attempt": attempt,
					"next": []string{fmt.Sprintf("haro step wait %s %s", id, step)}}, nil
			}
		}
		return nil, fmt.Errorf("the detached run started an unknown attempt: %q", data)
	}
	return nil, &engine.Error{Code: "start_timeout", Message: "the step did not start in " + detachWait.String()}
}

// writeStarted leaves the number of the attempt for the process that waits in
// detach. That process never sees half a number. If the file cannot be written,
// it answers when the run ends.
func writeStarted(path string, attempt int) {
	if err := os.WriteFile(path+".new", []byte(fmt.Sprint(attempt)), 0o600); err == nil {
		_ = statefile.Rename(path+".new", path)
	}
}

// finishedRun returns what a detached run printed.
func finishedRun(log *os.File) (any, error) {
	if _, err := log.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(log)
	if err != nil {
		return nil, err
	}
	var out struct {
		Error *engine.Error `json:"error"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("the detached run failed: %s", data)
	}
	if out.Error != nil {
		return nil, out.Error
	}
	return json.RawMessage(data), nil
}
