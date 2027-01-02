package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/HectorCortes/haro/internal/agent"
	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/process"
)

const quickQuotaTimeout = 2 * time.Second

// Quota checks all supported adapters in parallel.
func (e *Engine) Quota(ctx context.Context) []agent.Quota {
	queries := make(map[accountKey][]string, len(e.agents))
	for name := range e.agents {
		queries[accountKey{name, ""}] = nil
	}
	if local, err := e.localRunAccounts(); err == nil {
		ctx, cancel := context.WithTimeout(ctx, quickQuotaTimeout)
		rows, _ := local.snapshot(ctx)
		cancel()
		for _, row := range rows {
			queries[accountKey{row.CLI, row.Alias}] = nil
		}
	}
	return e.quotas(ctx, queries, false)
}

func (e *Engine) addQuota(ctx context.Context, u *UsageSummary) {
	if u == nil || ctx.Err() != nil {
		return
	}
	steps := u.Steps
	if u.Step != nil {
		steps = []StepUsage{*u.Step}
	}
	queries := make(map[accountKey][]string)
	for _, step := range steps {
		for harness, models := range step.requestedModels {
			queries[harness] = append(queries[harness], models...)
		}
	}
	if len(queries) != 0 {
		quotas := e.quotas(ctx, queries, true)
		if ctx.Err() == nil {
			u.Quota = quotas
		}
	}
}

func (e *Engine) quotas(ctx context.Context, queries map[accountKey][]string, quick bool) []agent.Quota {
	timeout := 10 * time.Second
	if quick {
		timeout = quickQuotaTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	names := slices.SortedFunc(maps.Keys(queries), func(a, b accountKey) int {
		if a.harness != b.harness {
			return strings.Compare(a.harness, b.harness)
		}
		return strings.Compare(a.alias, b.alias)
	})
	quotas := make([]agent.Quota, len(names))
	var pending sync.WaitGroup
	for i, name := range names {
		pending.Go(func() {
			quotas[i] = e.quota(ctx, name, queries[name], quick)
		})
	}
	pending.Wait()
	now := time.Now()
	for i := range quotas {
		q := &quotas[i]
		if !q.ObtainedAt.IsZero() {
			age := int64(max(0, now.Sub(q.ObtainedAt)) / time.Second)
			q.AgeSeconds = &age
		}
		for j := range q.Windows {
			w := &q.Windows[j]
			if !w.ResetsAt.IsZero() && !now.Before(w.ResetsAt) {
				w.UsedPercent, w.Reason, w.Message = nil, "already_reset", "This quota window has already reset."
			}
		}
	}
	return quotas
}

func (e *Engine) quota(ctx context.Context, key accountKey, models []string, quick bool) (q agent.Quota) {
	name := key.harness
	adapter := e.agents[name]
	defer func() { q.Harness, q.Account = name, key.alias }()
	if reporter, ok := adapter.(agent.QuotaReporter); ok {
		return e.reportedQuota(ctx, key, reporter)
	}
	asker, ok := adapter.(agent.QuotaAsker)
	if !ok {
		return agent.Quota{Reason: "not_offered", Message: "This CLI does not offer quota figures."}
	}
	run := func(args []string, conversation func(io.Reader, io.Writer) ([]byte, error)) ([]byte, error) {
		return e.runCLI(ctx, name, e.state(), nil, args, conversation)
	}
	q, err := asker.AskQuota(ctx, agent.QuotaQuery{Run: run, Models: models, Quick: quick})
	var known *agent.QuotaError
	switch {
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		return agent.Quota{Reason: "no_answer", Message: "The quota check did not answer in time."}
	case errors.As(err, &known):
		return agent.Quota{Reason: known.Reason, Message: known.Message}
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, os.ErrNotExist):
		return agent.Quota{Reason: "not_installed", Message: "Haro could not find the CLI executable."}
	case err != nil:
		return agent.Quota{Reason: "failed", Message: "The quota check failed."}
	default:
		q.Source, q.ObtainedAt = "asked", time.Now().UTC()
		return q
	}
}

func (e *Engine) reportedQuota(ctx context.Context, key accountKey, reporter agent.QuotaReporter) agent.Quota {
	attempts, err := e.st.QuotaAttempts(ctx, key.harness, key.alias)
	if err != nil && ctx.Err() == nil {
		return agent.Quota{Reason: "failed", Message: "Haro could not read the recorded attempts."}
	}
	var newest agent.Quota
	for _, a := range attempts {
		if ctx.Err() != nil {
			break
		}
		started, err := time.Parse(time.RFC3339Nano, a.StartedAt)
		if err != nil {
			continue
		}
		ended, _ := time.Parse(time.RFC3339Nano, a.EndedAt)
		if !ended.IsZero() && ended.Before(newest.ObtainedAt) {
			continue // this attempt ended before the figure we already have
		}
		path := filepath.Join(e.attemptDir(a.Execution, a.Step, a.Number), "stdout.log")
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		q, ok := reporter.ReportedQuota(quotaLog{ctx, io.LimitReader(f, maxLog)}, started)
		_ = f.Close()
		if ok && q.ObtainedAt.After(newest.ObtainedAt) {
			newest = q
		}
	}
	if newest.ObtainedAt.IsZero() {
		if ctx.Err() != nil {
			return agent.Quota{Reason: "no_answer", Message: "The quota check did not answer in time."}
		}
		return agent.Quota{Reason: "no_figure", Message: "No recent attempt in this project reported quota."}
	}
	newest.Source = "last_attempt"
	return newest
}

type quotaLog struct {
	ctx context.Context
	in  io.Reader
}

func (r quotaLog) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.in.Read(p)
}

var errQuotaOutput = agent.NewQuotaError("not_understood", "The CLI exceeded the quota check's output limit.")

func (e *Engine) cliBinary(name string) string {
	binary := e.binary(name)
	if filepath.Base(binary) != binary && !filepath.IsAbs(binary) {
		binary = filepath.Join(e.root, binary) // a CLI of the project: steps find it in their worktree
	}
	return binary
}

func (e *Engine) runCLI(ctx context.Context, name, dir string, env map[string]string, args []string, conversation func(io.Reader, io.Writer) ([]byte, error)) ([]byte, error) {
	entries := gitrepo.CleanEnv()
	for _, values := range []map[string]string{e.cfg.Harnesses[name].Env, env} {
		for k, v := range values {
			if !strings.HasPrefix(strings.ToUpper(k), "HARO_KEY_") {
				entries = append(entries, k+"="+v)
			}
		}
	}
	return runCLI(ctx, e.cliBinary(name), dir, e.accountEnv(name, "", entries), args, conversation)
}

func runCLI(ctx context.Context, binary, dir string, env, args []string, conversation func(io.Reader, io.Writer) ([]byte, error)) ([]byte, error) {
	cmd := exec.Command(binary, args...)
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	tag := "HARO_CLI_CHECK=" + rand.Text()
	cmd.Dir, cmd.Env = dir, env
	cmd.Env = append(cmd.Env, "PWD="+cmd.Dir, tag)
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var stdout, stderr bytes.Buffer
	cmd.Stderr = quotaOutput{&stderr, stop}
	var data []byte
	var err error
	if conversation == nil {
		cmd.Stdout = quotaOutput{&stdout, stop}
		err = process.Run(ctx, cmd, tag, false)
		data = stdout.Bytes()
		if err != nil {
			data = bytes.Join([][]byte{data, stderr.Bytes()}, []byte("\n"))
		}
	} else {
		data, err = talk(ctx, cmd, tag, func(r io.Reader, w io.Writer) ([]byte, error) {
			limited := &io.LimitedReader{R: r, N: maxQuotaOutput}
			data, err := conversation(limited, w)
			if limited.N == 0 {
				return nil, errQuotaOutput
			}
			return data, err
		})
	}
	if errors.Is(context.Cause(ctx), errQuotaOutput) {
		return nil, errQuotaOutput
	}
	return data, err
}

const maxQuotaOutput = 1 << 20

type quotaOutput struct {
	buf  *bytes.Buffer
	stop context.CancelCauseFunc
}

func (w quotaOutput) Write(p []byte) (int, error) {
	if len(p) > maxQuotaOutput-w.buf.Len() {
		w.stop(errQuotaOutput)
		return 0, errQuotaOutput
	}
	return w.buf.Write(p)
}
