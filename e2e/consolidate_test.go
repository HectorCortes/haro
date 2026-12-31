//go:build !windows

package e2e

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestConsolidationWalk(t *testing.T) {
	t.Parallel()
	seeds := []int{0, 24, 35, 95, 146, 173}
	if value := os.Getenv("HARO_CONSOLIDATION_WALK_SEEDS"); value != "" {
		count, err := strconv.Atoi(value)
		if err != nil || count < 1 {
			t.Fatalf("invalid seed count %q", value)
		}
		seeds = make([]int, count)
		for i := range seeds {
			seeds[i] = i
		}
	}
	for _, seed := range seeds {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			walkConsolidation(t, seed)
		})
	}
}

const sharedSolutionBase = "agent\ncontext one\ncontext two\ncontext three\nuser\ncontext four\ncontext five\ncontext six\noutside\n"

func (p *proj) addSolutionLine(folder, author, line string) {
	p.t.Helper()
	file := filepath.Join(folder, "shared.txt")
	p.write(file, strings.Replace(p.read(file), author+"\n", author+"\n"+line+"\n", 1))
}

func agentSolutionLine(line string) string {
	return "sed '/^agent$/a\\\n" + line + "\n' shared.txt > shared.next; mv shared.next shared.txt"
}

func walkNext(status obj, feedback string) []string {
	return strings.Fields(strings.ReplaceAll(get(status, "next.0"), "<text>", feedback))
}

func walkPatches(t *testing.T, p *proj, id string) string {
	t.Helper()
	var patches strings.Builder
	err := filepath.WalkDir(p.run(id), func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(path, ".patch") {
			contents, err := os.ReadFile(path)
			patches.Write(contents)
			return err
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return patches.String()
}

func walkConsolidation(t *testing.T, seed int) {
	const w, w2, k, check = "implement@t2", "finish_part@t2", "consolidate@t2", "test@t2"
	random := rand.New(rand.NewPCG(uint64(seed), 37))
	author := seed%2 == 0
	policy := ""
	if author {
		policy = authorPolicy
	}
	p, id, main := twoWriterProject(t, "echo writer-one > app.txt", "echo writer-two > second.txt", policy)
	if author {
		p.env = append(p.env, "DISTINCT_CLAUDE_SESSIONS=1")
	}
	p.twoWriterItem(id, "t1")
	p.write(filepath.Join(main, "shared.txt"), sharedSolutionBase)
	p.git("-C", main, "add", "shared.txt")
	p.git("-C", main, "commit", "-qm", "Add shared file")
	var trace []string
	defer func() {
		if t.Failed() {
			t.Logf("seed %d operations:\n%s", seed, strings.Join(trace, "\n"))
		}
	}()
	feedback := map[string]string{}
	written := map[string]string{}
	checked := map[string]bool{}
	branch := get(p.ok("status", id), "branch")
	run := func(action, step string, flags ...string) {
		t.Helper()
		args := append([]string{"step", action, id, step}, flags...)
		trace = append(trace, strings.Join(args, " "))
		writer := ""
		if author && action == "run" && step == k {
			writer = get(getStep(p.ok("status", id), k), "consolidation.step")
		}
		v, exit := p.haro(args...)
		if exit != 0 && get(v, "error.code") != "join_conflict" {
			t.Fatalf("action refused: %s", dump(v))
		}
		if action == "reopen" {
			if i := slices.Index(flags, "--feedback"); i >= 0 {
				feedback[step] = flags[i+1]
			}
		}
		if action == "run" && feedback[step] != "" {
			contains(t, "reopen feedback in prompt", p.prompt(step), feedback[step])
			delete(feedback, step)
		}
		if author && action == "run" && step == k {
			checkAuthorContinuation(t, p, id, step, writer, v)
		}
	}
	reopen := func(step string) {
		run("reopen", step, "--cascade", "--feedback", fmt.Sprintf("walk-feedback-%d", len(trace)))
	}
	outside := func(file string) {
		trace = append(trace, "outside commit to "+file)
		line := fmt.Sprintf("outside-%d", len(trace))
		p.write(filepath.Join(main, file), line+"\n")
		p.addSolutionLine(main, "outside", line)
		p.git("-C", main, "add", "--", file, "shared.txt")
		p.git("-C", main, "commit", "-qm", line)
	}
	write := func(folder, author string) string {
		name := fmt.Sprintf("walk-%s-%d.txt", author, len(trace))
		written[name] = author
		if folder != "" {
			p.addSolutionLine(folder, author, name)
		}
		return name
	}
	verify := func(status obj) {
		t.Helper()
		if len(written) == 0 {
			return
		}
		history := p.git("log", "--format=", "-p", branch, "--", "shared.txt")
		patches := walkPatches(t, p, id)
		for name := range written {
			if strings.Contains(history, name) || strings.Contains(patches, name) {
				continue
			}
			found := slices.ContainsFunc(status["steps"].([]any), func(step any) bool {
				folder := get(step, "worktree")
				if folder == "" {
					return false
				}
				body, err := os.ReadFile(filepath.Join(folder, "shared.txt"))
				return err == nil && strings.Contains(string(body), name)
			})
			if !found {
				t.Errorf("%s disappeared from the branch, worktrees and patches", name)
			}
		}
		for _, step := range []string{w, w2, k} {
			commit := get(getStep(status, step), "commit")
			if commit == "" || checked[commit] {
				continue
			}
			checked[commit] = true
			diff := p.git("show", "--format=", commit, "--", "shared.txt")
			var agent, user bool
			for name, author := range written {
				if strings.Contains(diff, "\n+"+name+"\n") || strings.HasSuffix(diff, "\n+"+name) {
					agent = agent || author == "agent"
					user = user || author == "user"
				}
			}
			report := getStep(p.ok("report", id), step)
			joined, by := "consolidated", ""
			if step == k {
				// A repair is its own part. Its trailer names the step, and
				// the report reserves joined and joined_by for the writers.
				joined = ""
			} else if !agent && !user {
				continue
			} else if user {
				joined = "by_hand"
			}
			if agent && step != k {
				by = k
			}
			want(t, "joined", get(report, "joined"), joined)
			want(t, "joined_by", get(report, "joined_by"), by)
			message := p.git("show", "-s", "--format=%B", commit)
			contains(t, "step trailer", message, "Haro-Step: "+step)
			if strings.Contains(message, "Haro-Consolidated-By: "+k) != (by != "") {
				t.Errorf("unexpected attribution in commit %s: %s", commit, message)
			}
		}
	}
	first := func(status obj) {
		t.Helper()
		args := walkNext(status, "walk")
		if len(args) < 5 || args[1] != "step" {
			t.Fatalf("no actionable next: %s", dump(status))
		}
		action, step := args[2], args[4]
		flags := slices.DeleteFunc(args[5:], func(flag string) bool { return flag == "--detach" })
		if action == "reopen" && step == "<step" {
			step, flags = w, []string{"--cascade", "--feedback", "walk"}
		}
		run(action, step, flags...)
	}
	nextRuns := func(status obj, step string) bool {
		return strings.HasPrefix(get(status, "next.0")+" ", "haro step run "+id+" "+step+" ")
	}

	run("run", w)
	outside("app.txt")
	run("complete", w)
	for turn := range 36 {
		status := p.ok("status", id)
		verify(status)
		if get(status, "status") == "completed" {
			return
		}
		ks := getStep(status, k)
		writer := get(ks, "consolidation.step")
		conflictFile := get(getStep(status, writer), "conflicts.0")
		conflict := conflictFile != ""
		is := func(step, state string) bool { return get(getStep(status, step), "status") == state }
		if turn < 12 {
			var choices []func()
			if conflict {
				choices = append(choices, func() {
					trace = append(trace, "hand edit")
					folder := get(getStep(status, writer), "worktree")
					write(folder, "user")
					p.write(filepath.Join(folder, conflictFile), "hand solution\n")
					if random.IntN(2) == 0 {
						target := writer
						if is(k, "awaiting_close") {
							target = k
						}
						run("complete", target, "--accept-changes")
					}
				})
			}
			if is(w2, "awaiting_close") || is(k, "awaiting_close") && conflictFile == "second.txt" {
				choices = append(choices, func() { outside("second.txt") })
			} else if is(k, "awaiting_close") || is(w, "awaiting_close") {
				choices = append(choices, func() { outside("app.txt") })
			}
			if is(k, "awaiting_close") && !conflict {
				choices = append(choices, func() { run("skip", k, "--reason", "walk") })
			}
			for _, step := range []string{w, w2, "specify", k} {
				if step == k && get(ks, "consolidation.attempts_used") == get(ks, "consolidation.attempts_allowed") {
					continue
				}
				if is(step, "completed") || step == k && conflict && is(step, "awaiting_close") {
					choices = append(choices, func() { reopen(step) })
				}
			}
			if get(status, "next.0") == "haro step run "+id+" "+check {
				choices = append(choices, func() { outside("app.txt") })
			}
			if len(choices) > 0 && random.IntN(4) == 0 {
				choices[random.IntN(len(choices))]()
				status = p.ok("status", id)
				verify(status)
			}
		} else if is(check, "failed") && nextRuns(status, check) {
			// Once the random part is over, fix the failed check if the
			// sequence left no consolidation repair to make the fix.
			trace = append(trace, "outside commit fixes check")
			p.git("-C", main, "rm", "broken")
			p.git("-C", main, "commit", "-qm", "Fix check")
			status = p.ok("status", id)
			verify(status)
		}
		if nextRuns(status, k) {
			writer = get(getStep(status, k), "consolidation.step")
			file := get(getStep(status, writer), "conflicts.0")
			if file == "" {
				file = "app.txt"
			}
			script := ":"
			switch {
			case turn < 12 && random.IntN(5) == 0:
				script = `RESULT='{"outcome":"fail","summary":"walk failure","findings":[]}'`
			case turn >= 12 || random.IntN(4) != 0:
				name := write("", "agent")
				script = agentSolutionLine(name) + "; echo agent-solution > " + file + "; rm -f broken"
				if turn < 5 && seed%3 == 0 {
					script += "; touch broken"
				}
			}
			trace = append(trace, "agent script: "+script)
			p.agent(k, script)
		}
		first(status)
	}
	t.Fatal("execution did not finish")
}

func TestConsolidationKeepsRepairAfterRelist(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"failed", "awaiting_close", "awaiting_approval", "access_approved"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			p, id, _ := parallelConflictProject(t, "")
			const k = "consolidate@t2"
			var outside string
			p.fails("join_conflict", "step", "complete", id, "implement@t2")
			p.agent(k, `echo solution > app.txt; touch broken`)
			p.closed(id, k)
			p.step("failed", id, "test@t2")
			p.ok("step", "reopen", id, k, "--cascade", "--feedback", "remove the broken file")
			switch state {
			case "failed":
				p.agent(k, `RESULT='{"outcome":"fail","summary":"repair failed","findings":[]}'`)
				p.step(state, id, k)
			case "awaiting_close":
				p.agent(k, `rm broken`)
				p.step(state, id, k)
			default:
				outside = p.folder("outside")
				p.agent(k, `DENY_READ="`+outside+`/notes.txt"; RESULT='{"outcome":"needs_access","summary":"needs notes","findings":[]}'`)
				p.step("awaiting_approval", id, k)
				if state == "access_approved" {
					p.ok("step", "allow", id, k, "--path", outside)
				}
			}
			contains(t, "original repair feedback", p.prompt(k), "remove the broken file")
			p.ok("step", "reopen", id, "specify", "--cascade", "--feedback", "reissue the same list")
			p.list(items("t1=", "t2="))
			p.closed(id, "specify")
			want(t, "writer restored", p.status(id, "implement@t2"), "completed")
			wantState := state
			if state == "access_approved" {
				wantState = "pending"
			}
			want(t, "consolidator retained", p.status(id, k), wantState)
			next := get(p.ok("status", id), "next")
			contains(t, "repair still offered", next, k)
			if state == "awaiting_approval" {
				p.ok("step", "allow", id, k, "--path", outside)
			}
			if state != "awaiting_close" {
				if strings.Contains(next, "step allow "+id+" "+k) && state != "awaiting_approval" {
					p.ok("step", "allow", id, k)
				}
				p.agent(k, `rm broken`)
				p.step("awaiting_close", id, k)
			}
			p.ok("step", "complete", id, k)
			p.step("completed", id, "test@t2")
			want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
		})
	}
}

func TestConsolidationSkipRepairSavesDraft(t *testing.T) {
	t.Parallel()
	const k = "consolidate@t2"
	p, id, main := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent(k, "echo joined > app.txt")
	p.closed(id, k)
	p.ok("step", "reopen", id, k, "--feedback", "repair the joined work")
	p.agent(k, "echo uncommitted-repair > repair.txt")
	attempt := p.step("awaiting_close", id, k)
	p.ok("step", "skip", id, k, "--reason", "keep the original join")
	want(t, "repair skipped", p.status(id, k), "skipped")
	want(t, "earlier join kept", p.read(filepath.Join(main, "app.txt")), "joined\n")
	patch := filepath.Join(get(attempt, "attempts.0.evidence"), "changes.patch")
	contains(t, "draft kept", p.read(patch), "uncommitted-repair")
	p.ok("step", "reopen", id, "specify", "--cascade", "--feedback", "make the same list")
	p.closed(id, "specify")
	want(t, "repair still skipped after unchanged list", p.status(id, k), "skipped")
}

func TestConsolidationRepeatedConflictKeepsBothAuthors(t *testing.T) {
	t.Parallel()
	const k, w = "consolidate@t2", "implement@t2"
	for _, agentFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("agent-first-%t", agentFirst), func(t *testing.T) {
			t.Parallel()
			p, id, main := parallelConflictProject(t, "")
			conflict := p.fails("join_conflict", "step", "complete", id, w)
			folder := get(conflict, "error.details.worktree")
			if agentFirst {
				p.agent(k, "echo earlier > app.txt; echo agent > agent.txt")
				p.step("awaiting_close", id, k)
				p.outsideCommit(main, "app.txt", "outside")
				p.fails("join_conflict", "step", "complete", id, k)
				p.write(filepath.Join(folder, "app.txt"), "later\n")
				p.write(filepath.Join(folder, "user.txt"), "user\n")
				p.ok("step", "complete", id, w, "--accept-changes")
			} else {
				p.write(filepath.Join(folder, "app.txt"), "earlier\n")
				p.write(filepath.Join(folder, "user.txt"), "user\n")
				p.outsideCommit(main, "app.txt", "outside")
				p.fails("join_conflict", "step", "complete", id, w, "--accept-changes")
				p.agent(k, "echo later > app.txt; echo agent > agent.txt")
				p.closed(id, k)
			}
			want(t, "agent file", p.read(filepath.Join(main, "agent.txt")), "agent\n")
			want(t, "user file", p.read(filepath.Join(main, "user.txt")), "user\n")
			writer := getStep(p.ok("report", id), w)
			want(t, "joined", get(writer, "joined"), "by_hand")
			want(t, "joined by", get(writer, "joined_by"), k)
			contains(t, "trailer", p.git("-C", main, "log", "-1", "--format=%B"), "Haro-Consolidated-By: "+k)
		})
	}
}

func TestConsolidationRepeatedConflictCleanMergeKeepsAuthor(t *testing.T) {
	t.Parallel()
	const k, w = "consolidate@t2", "implement@t2"
	for _, tc := range []struct {
		name            string
		first           string
		alreadyOnBranch bool
		wantJoined      string
		wantJoinedBy    string
	}{
		{"agent then user", "agent", false, "by_hand", k},
		{"user then agent", "user", false, "by_hand", k},
		{"agent change already on branch", "agent", true, "by_hand", ""},
		{"user change already on branch", "user", true, "consolidated", k},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, id, main := parallelConflictProject(t, "")
			p.outsideCommit(main, "shared.txt", strings.TrimSuffix(sharedSolutionBase, "\n"))
			conflict := p.fails("join_conflict", "step", "complete", id, w)
			folder := get(conflict, "error.details.worktree")
			closer := w
			flags := []string{"--accept-changes"}
			if tc.first == "agent" {
				p.agent(k, agentSolutionLine("earlier-line")+"; echo earlier > app.txt")
				p.step("awaiting_close", id, k)
				closer, flags = k, nil
			} else {
				p.addSolutionLine(folder, "user", "earlier-line")
				p.write(filepath.Join(folder, "app.txt"), "earlier\n")
			}
			if tc.alreadyOnBranch {
				p.addSolutionLine(main, tc.first, "earlier-line")
			}
			p.addSolutionLine(main, "outside", "branch-line")
			p.write(filepath.Join(main, "app.txt"), "outside\n")
			p.git("-C", main, "add", "app.txt", "shared.txt")
			p.git("-C", main, "commit", "-qm", "Advance the branch during consolidation")

			args := append([]string{"step", "complete", id, closer}, flags...)
			repeated := p.fails("join_conflict", args...)
			want(t, "only app.txt conflicts", get(repeated, "error.details.files"), "[app.txt]")
			contains(t, "the merged file has both lines", p.read(filepath.Join(folder, "shared.txt")), "earlier-line", "branch-line")
			if tc.first == "agent" {
				p.write(filepath.Join(folder, "app.txt"), "later\n")
				p.ok("step", "complete", id, w, "--accept-changes")
			} else {
				p.agent(k, "echo later > app.txt")
				p.closed(id, k)
			}
			contains(t, "the merged lines reach the branch", p.read(filepath.Join(main, "shared.txt")), "earlier-line", "branch-line")
			writer := getStep(p.ok("report", id), w)
			want(t, "joined", get(writer, "joined"), tc.wantJoined)
			want(t, "joined by", get(writer, "joined_by"), tc.wantJoinedBy)
			message := p.git("-C", main, "log", "-1", "--format=%B")
			if strings.Contains(message, "Haro-Consolidated-By: "+k) != (tc.wantJoinedBy != "") {
				t.Errorf("unexpected commit attribution: %s", message)
			}
		})
	}
}

func TestConsolidationExhaustedRepairConflictChoices(t *testing.T) {
	t.Parallel()
	const k = "consolidate@t2"
	p, id, main := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent(k, "echo joined > app.txt")
	p.closed(id, k)
	p.ok("step", "reopen", id, k, "--feedback", "repair the joined work")
	p.agent(k, "echo repair > app.txt")
	p.step("awaiting_close", id, k)
	p.outsideCommit(main, "app.txt", "outside")
	conflict := p.fails("join_conflict", "step", "complete", id, k)
	allow := "haro step allow " + id + " " + k
	complete := "haro step complete " + id + " " + k + " --accept-changes"
	contains(t, "conflict choices", get(conflict, "error.message"), allow, complete)
	contains(t, "next choices", get(p.ok("status", id), "next"), allow, complete)
	p.write(filepath.Join(get(conflict, "error.details.worktree"), "app.txt"), "repaired by hand\n")
	p.ok("step", "complete", id, k, "--accept-changes")
	want(t, "repair joined", p.status(id, k), "completed")
}

func TestConsolidationReopenConflictKeepsFeedback(t *testing.T) {
	t.Parallel()
	const k, w = "consolidate@t2", "implement@t2"
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprintf("retry-%t", retry), func(t *testing.T) {
			t.Parallel()
			p, id, main := parallelConflictProject(t, "")
			p.fails("join_conflict", "step", "complete", id, w)
			if retry {
				p.agent(k, ":")
				p.step("failed", id, k)
			} else {
				p.agent(k, "echo draft > app.txt")
				p.step("awaiting_close", id, k)
			}
			p.ok("step", "reopen", id, k, "--feedback", "EXPLICIT REOPEN FEEDBACK")
			if retry {
				p.outsideCommit(main, "app.txt", "branch advanced")
				p.fails("join_conflict", "step", "complete", id, w)
			}
			p.agent(k, "echo solution > app.txt")
			p.closed(id, k)
			contains(t, "reopen feedback in prompt", p.prompt(k), "EXPLICIT REOPEN FEEDBACK")
		})
	}
}

func TestConsolidationSnapshotsSurviveGC(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"ask", "after attempt"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			policy := ""
			if state == "ask" {
				policy = "\n    consolidate: ask"
			}
			p, id, main := parallelConflictProject(t, policy)
			conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
			if get(conflict, "error.details.worktree") == "" {
				t.Fatal("missing conflict worktree")
			}
			if state == "after attempt" {
				p.agent("consolidate@t2", `echo draft > app.txt; RESULT='{"outcome":"fail","summary":"needs another try","findings":[]}'`)
				p.step("failed", id, "consolidate@t2")
			}
			p.git("gc", "--prune=now")
			p.git("-C", main, "gc", "--prune=now")
			contains(t, "snapshots retained in shared refs", p.git("for-each-ref", "refs/haro/"), "refs/haro/"+id+"/implement@t2/")
			p.ok("status", id)
			if state == "ask" {
				p.ok("step", "allow", id, "consolidate@t2")
			}
			p.agent("consolidate@t2", `echo solution > app.txt`)
			p.step("awaiting_close", id, "consolidate@t2")
			p.git("gc", "--prune=now")
			p.git("-C", main, "gc", "--prune=now")
			p.ok("status", id)
			p.ok("step", "complete", id, "consolidate@t2")
			want(t, "closed part refs removed", p.git("for-each-ref", "refs/haro/"+id+"/implement@t2/"), "")
			p.step("completed", id, "test@t2")
			want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
			want(t, "snapshot refs removed", p.git("for-each-ref", "refs/haro/"), "")
		})
	}
}

func TestConsolidationWriterCloseDecidesState(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"pending", "failed", "awaiting_approval", "access_approved", "cancelled"} {
		for _, join := range []string{"git", "hand", "consolidator"} {
			t.Run(state+"/"+join, func(t *testing.T) {
				t.Parallel()
				p, id, main := parallelConflictProject(t, "")
				const k, writer = "consolidate@t2", "implement@t2"
				conflict := p.fails("join_conflict", "step", "complete", id, writer)
				switch state {
				case "failed":
					p.agent(k, `RESULT='{"outcome":"fail","summary":"failed","findings":[]}'`)
					p.step("failed", id, k)
				case "awaiting_approval", "access_approved":
					outside := p.folder("outside")
					p.agent(k, `DENY_READ="`+outside+`/notes.txt"; RESULT='{"outcome":"needs_access","summary":"needs notes","findings":[]}'`)
					p.step("awaiting_approval", id, k)
					if state == "access_approved" || join == "consolidator" {
						p.ok("step", "allow", id, k, "--path", outside)
					}
				case "cancelled":
					p.agent(k, `touch "$FAKE/solving"; sleep 60`)
					p.ok("step", "run", id, k, "--detach")
					waitFor(t, "agent is solving", func() bool { return isThere(filepath.Join(p.fake, "solving")) })
					p.ok("step", "cancel", id, k)
				}
				switch join {
				case "git":
					p.outsideCommit(main, "app.txt", "second")
					p.ok("step", "complete", id, writer)
				case "hand":
					p.write(filepath.Join(get(conflict, "error.details.worktree"), "app.txt"), "by hand\n")
					p.ok("step", "complete", id, writer, "--accept-changes")
				case "consolidator":
					p.agent(k, `echo solution > app.txt`)
					p.closed(id, k)
				}
				status, reason := stepState(t, p, id, k)
				switch join {
				case "git":
					want(t, "consolidation skipped", status, "skipped")
					want(t, "skip reason", reason, "joined without a conflict")
				case "hand":
					want(t, "consolidation skipped", status, "skipped")
					want(t, "skip reason", reason, "solved by hand")
				default:
					want(t, "consolidation completed", status, "completed")
				}
				p.fails("invalid_state", "step", "run", id, k)
				p.step("completed", id, "test@t2")
				want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
			})
		}
	}
}

func TestConsolidationDropsRepairWhenWorkIsRewritten(t *testing.T) {
	t.Parallel()
	for _, rewrite := range []string{"writer reopened", "item changed"} {
		t.Run(rewrite, func(t *testing.T) {
			t.Parallel()
			p, id, _ := parallelConflictProject(t, "")
			const k, writer = "consolidate@t2", "implement@t2"
			p.fails("join_conflict", "step", "complete", id, writer)
			p.agent(k, `echo solution > app.txt; touch broken`)
			p.closed(id, k)
			p.step("failed", id, "test@t2")
			p.ok("step", "reopen", id, k, "--cascade", "--feedback", "old repair feedback")
			p.agent(k, `RESULT='{"outcome":"fail","summary":"repair failed","findings":[]}'`)
			p.step("failed", id, k)
			if rewrite == "writer reopened" {
				p.ok("step", "reopen", id, writer, "--cascade", "--feedback", "rewrite the work")
			} else {
				p.ok("step", "reopen", id, "specify", "--cascade", "--feedback", "change the item")
				p.list(items("t1", "t2=Revised item"))
				p.closed(id, "specify")
			}
			p.fails("invalid_state", "step", "run", id, k)
			p.writer("t2", "rm broken; echo revised > revised.txt")
			p.item(id, "t2")
			status, reason := stepState(t, p, id, k)
			want(t, "consolidator skipped", status, "skipped")
			want(t, "clean join", reason, "joined without a conflict")
			want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
		})
	}
}

func TestConsolidationStatusWarnsAboutMissingSnapshot(t *testing.T) {
	t.Parallel()
	p, id, _ := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `echo solution > app.txt`)
	p.step("awaiting_close", id, "consolidate@t2")
	file := filepath.Join(p.run(id), "steps", "implement@t2.conflict")
	var record obj
	if err := json.Unmarshal([]byte(p.read(file)), &record); err != nil {
		t.Fatal(err)
	}
	record["Seen"] = strings.Repeat("a", 40)
	p.write(file, dump(record))
	contains(t, "missing snapshot warning", get(p.ok("status", id), "warnings"), "snapshot", "implement@t2")
}

func TestConsolidationLegacyDefinitionStillAsks(t *testing.T) {
	t.Parallel()
	p := parallelFixture(t, "true")
	p.writer("t1", "echo first > app.txt")
	p.writer("t2", "echo second > app.txt")
	id, _, _ := p.start()
	db, err := sql.Open("sqlite", filepath.Join(p.dir, ".haro", "state", "haro.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	_, err = db.Exec(`UPDATE executions SET definition = json_set(
		json_set(json_remove(definition, '$.steps[1].steps[1]'),
			'$.steps[1].steps[1].depends_on', json_array('implement')),
		'$.steps[1].consolidate', 'ask') WHERE id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	p.closed(id, "specify")
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	contains(t, "legacy choices", get(conflict, "error.message"), "Ask the user")
	want(t, "no generated step", p.status(id, "consolidate@t2"), "missing")
	p.write(filepath.Join(get(conflict, "error.details.worktree"), "app.txt"), "by hand\n")
	p.ok("step", "complete", id, "implement@t2", "--accept-changes")
	p.step("completed", id, "test@t2")
}

func TestConsolidationRelistDuringConflict(t *testing.T) {
	t.Parallel()
	for _, second := range []string{"t2=", "t2=Second revised"} {
		t.Run(second, func(t *testing.T) {
			p, id, _ := parallelConflictProject(t, "")
			p.fails("join_conflict", "step", "complete", id, "implement@t2")
			if second != "t2=" {
				p.agent("consolidate@t2", `echo draft > app.txt; RESULT='{"outcome":"fail","summary":"draft only","findings":[]}'`)
				p.step("failed", id, "consolidate@t2")
			}
			p.ok("step", "reopen", id, "specify", "--cascade", "--feedback", "remake the list")
			p.list(items("t1=", second))
			p.closed(id, "specify")
			p.writer("t2", "echo revised > revised.txt")
			p.item(id, "t2")
			want(t, "new writer joined cleanly", p.status(id, "consolidate@t2"), "skipped")
			want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
		})
	}
}

func TestConsolidationWaitsForReopenedEarlierItem(t *testing.T) {
	t.Parallel()
	p := parallelFixture(t, "true")
	p.list(items("t1", "t2", "t3"))
	p.writer("t1", "echo first > app.txt")
	p.writer("t2", "echo second > app.txt")
	p.writer("t3", "echo third > third.txt")
	id, _, _ := p.startParts()
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.ok("step", "reopen", id, "implement@t1", "--cascade", "--feedback", "add a detail")
	p.fails("dependencies_pending", "step", "run", id, "consolidate@t2")
	p.step("awaiting_close", id, "implement@t3")
	p.fails("not_its_turn", "step", "complete", id, "implement@t3")
	p.writer("t1", "echo detail > first.txt")
	p.item(id, "t1")
	p.fails("branch_moved", "step", "run", id, "consolidate@t2")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", "echo solution > app.txt")
	p.closed(id, "consolidate@t2")
	p.step("completed", id, "test@t2")
	p.ok("step", "complete", id, "implement@t3")
	p.step("completed", id, "test@t3")
}

func TestConsolidationBranchMovesDuringRun(t *testing.T) {
	t.Parallel()
	p, id, main := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `echo solution > app.txt; touch "$FAKE/solving"; while [ ! -f "$FAKE/continue" ]; do sleep 0.1; done`)
	p.ok("step", "run", id, "consolidate@t2", "--detach")
	waitFor(t, "agent is solving", func() bool { return isThere(filepath.Join(p.fake, "solving")) })
	p.fails("steps_running", "step", "reopen", id, "specify", "--cascade", "--feedback", "remake the list")
	p.outsideCommit(main, "unrelated.txt", "advanced during consolidation")
	p.write(filepath.Join(p.fake, "continue"), "")
	p.ok("step", "wait", id, "consolidate@t2")
	want(t, "branch still has the first writer", p.read(filepath.Join(main, "app.txt")), "first\n")
	p.ok("step", "complete", id, "consolidate@t2")
	want(t, "solution", p.read(filepath.Join(main, "app.txt")), "solution\n")
	want(t, "outside commit kept", p.read(filepath.Join(main, "unrelated.txt")), "advanced during consolidation\n")
}

func TestConsolidationKeepsAuthorAcrossRepeatedJoin(t *testing.T) {
	t.Parallel()
	for _, author := range []string{"agent", "user"} {
		t.Run(author, func(t *testing.T) {
			t.Parallel()
			p, id, main := parallelConflictProject(t, "")
			conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
			p.agent("consolidate@t2", `echo solution > app.txt`)
			p.step("awaiting_close", id, "consolidate@t2")
			args := []string{"step", "complete", id, "consolidate@t2"}
			if author == "user" {
				p.write(filepath.Join(get(conflict, "error.details.worktree"), "app.txt"), "user solution\n")
				args = append(args, "--accept-changes")
			}
			p.outsideCommit(main, "app.txt", "later edit")
			p.fails("join_conflict", args...)
			p.outsideCommit(main, "app.txt", "first")
			p.fails("branch_moved", "step", "run", id, "consolidate@t2")
			p.ok("step", "complete", id, "implement@t2")
			joined := "consolidated"
			if author == "user" {
				joined = "by_hand"
			}
			writer := getStep(p.ok("report", id), "implement@t2")
			want(t, "original author", get(writer, "joined"), joined)
			want(t, "consolidator still completed", p.status(id, "consolidate@t2"), "completed")
			contains(t, "original trailer", p.git("-C", main, "log", "-1", "--format=%B"), "Haro-Consolidated-By: consolidate@t2")
		})
	}
}

func TestConsolidationRunsInMarkedFolder(t *testing.T) {
	t.Parallel()
	p, id, main := parallelConflictProject(t, "")
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	dir := get(conflict, "error.details.worktree")
	p.agent("consolidate@t2", `grep '^|||||||' app.txt || exit 3; printf 'first\nsecond\n' > app.txt`)
	p.step("awaiting_close", id, "consolidate@t2")
	want(t, "work in the marked folder", p.read(filepath.Join(dir, "app.txt")), "first\nsecond\n")
	want(t, "branch still has first item", p.read(filepath.Join(main, "app.txt")), "first\n")
	contains(t, "prompt", p.prompt("consolidate@t2"), "Git could not join the work of implement@t2", "# Conflict", "# Part: implement@t1", "# Part: implement@t2", "_consolidate")
	p.fails("step_open", "step", "run", id, "implement@t2")
	p.fails("step_open", "step", "complete", id, "implement@t2", "--accept-changes")
}

func TestConsolidationClosesWriterAndRetainsItsArtifacts(t *testing.T) {
	t.Parallel()
	p, id, main := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `printf 'first\nsecond\n' > app.txt; touch supporting.txt; rm .haro/artifacts/task/t2/notes.md`)
	p.step("awaiting_close", id, "consolidate@t2")
	step := getStep(p.ok("status", id), "consolidate@t2")
	want(t, "writer in status", get(step, "consolidation.step"), "implement@t2")
	want(t, "attempt used", get(step, "consolidation.attempts_used"), "1")
	want(t, "additional file", get(step, "consolidation.other_files"), "[supporting.txt]")
	p.ok("step", "complete", id, "consolidate@t2")
	want(t, "accepted solution", p.read(filepath.Join(main, "app.txt")), "first\nsecond\n")
	want(t, "writer is closed", p.status(id, "implement@t2"), "completed")
	want(t, "consolidator is closed", p.status(id, "consolidate@t2"), "completed")
	report := p.ok("report", id)
	want(t, "join in the report", get(getStep(report, "implement@t2"), "joined"), "consolidated")
	want(t, "consolidator in the report", get(getStep(report, "implement@t2"), "joined_by"), "consolidate@t2")
	contains(t, "consolidator in usage", get(p.ok("usage", id), "steps"), "consolidate@t2")
	contains(t, "consolidator in stats", dump(p.ok("stats")), "consolidate")
	contains(t, "trailer", p.git("-C", main, "log", "-1", "--format=%B"), "haro(flow): implement@t2", "Haro-Step: implement@t2", "Haro-Consolidated-By: consolidate@t2")
	p.step("completed", id, "test@t2")
	contains(t, "artifact saved before consolidation", p.read(filepath.Join(main, ".haro/artifacts/task/t2/notes.md")), "notes")
}

func TestConsolidationBranchMovement(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"before", "unrelated", "conflicts again"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			p, id, main := parallelConflictProject(t, "")
			conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
			file := filepath.Join(get(conflict, "error.details.worktree"), "app.txt")
			if phase == "before" {
				p.outsideCommit(main, "app.txt", "second")
				p.fails("branch_moved", "step", "run", id, "consolidate@t2")
				p.ok("step", "complete", id, "implement@t2")
				want(t, "Git joined after branch move", p.status(id, "consolidate@t2"), "skipped")
				return
			}
			p.agent("consolidate@t2", `echo solution > app.txt`)
			p.step("awaiting_close", id, "consolidate@t2")
			if phase == "conflicts again" {
				p.outsideCommit(main, "app.txt", "later edit")
				p.fails("join_conflict", "step", "complete", id, "consolidate@t2")
				contains(t, "second conflict", p.read(file), "later edit", "solution")
				evidence := filepath.Dir(get(conflict, "error.details.agent_changes"))
				contains(t, "saved solution", p.read(filepath.Join(evidence, "earlier-consolidated.patch")), "+solution")
				p.agent("consolidate@t2", `echo solution > app.txt`)
				p.step("awaiting_close", id, "consolidate@t2")
			} else {
				p.outsideCommit(main, "unrelated.txt", "later edit")
			}
			p.ok("step", "complete", id, "consolidate@t2")
			want(t, "solution on advanced branch", p.read(filepath.Join(main, "app.txt")), "solution\n")
		})
	}
}

func TestConsolidationLeavesMarksAndDetectsHandEdits(t *testing.T) {
	t.Parallel()
	p, id, _ := parallelConflictProject(t, "")
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	file := filepath.Join(get(conflict, "error.details.worktree"), "app.txt")
	marked := p.read(file)
	p.agent("consolidate@t2", `true`)
	p.step("failed", id, "consolidate@t2")
	_, reason := stepState(t, p, id, "consolidate@t2")
	want(t, "marks failed the attempt", reason, "unresolved_conflicts")
	p.write(file, "hand edit before retry\n")
	p.fails("changed_by_hand", "step", "run", id, "consolidate@t2")
	p.agent("consolidate@t2", `grep 'hand edit before retry' app.txt || exit 3; echo first > app.txt`)
	p.ok("step", "run", id, "consolidate@t2", "--accept-changes")
	want(t, "one-side choice", get(getStep(p.ok("status", id), "consolidate@t2"), "consolidation.one_side"), "map[app.txt:branch]")
	p.write(file, marked)
	p.fails("unresolved_conflicts", "step", "complete", id, "consolidate@t2", "--accept-changes")
	p.write(file, "hand edit after retry\n")
	p.fails("changed_by_hand", "step", "complete", id, "consolidate@t2")
	p.ok("step", "complete", id, "consolidate@t2", "--accept-changes")
	want(t, "manual changes in the report", get(getStep(p.ok("report", id), "implement@t2"), "joined"), "by_hand")
}

func TestConsolidationRecoversClosing(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"cherry-pick --no-commit", "merge --ff-only"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			p, id, main := parallelConflictProject(t, "")
			conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
			file := filepath.Join(get(conflict, "error.details.worktree"), "app.txt")
			p.agent("consolidate@t2", `echo solution > app.txt`)
			p.step("awaiting_close", id, "consolidate@t2")
			args := []string{"step", "complete", id, "consolidate@t2"}
			killPartCommand(t, p, args, phase)
			p.git("gc", "--prune=now")
			p.git("-C", main, "gc", "--prune=now")
			if phase == "cherry-pick --no-commit" {
				want(t, "step awaits acceptance", p.status(id, "consolidate@t2"), "awaiting_close")
				want(t, "solution restored", p.read(file), "solution\n")
				p.ok(args...)
			}
			want(t, "consolidation close recovered", p.status(id, "consolidate@t2"), "completed")
			want(t, "writer close recovered", p.status(id, "implement@t2"), "completed")
			want(t, "solution on branch", p.read(filepath.Join(main, "app.txt")), "solution\n")
			p.partHistory(p.git("-C", main, "branch", "--show-current"), "t1", "t2")
		})
	}
}

func TestConsolidationRepairsFailedCheck(t *testing.T) {
	t.Parallel()
	p, id, main := parallelConflictProject(t, "\n    consolidate: {agents: [{harness: claude, model: resolver}], instructions: steps/verify.md}")
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `echo solution > app.txt; touch broken`)
	run := p.step("awaiting_close", id, "consolidate@t2")
	want(t, "configured candidate", get(run, "attempts.0.model"), "resolver")
	contains(t, "configured instructions", p.prompt("consolidate@t2"), "INSTRUCTIONS-verify")
	p.ok("step", "complete", id, "consolidate@t2")
	p.step("failed", id, "test@t2")
	contains(t, "repair suggested", get(p.ok("status", id), "next"), "consolidate@t2 --cascade --feedback <text>")
	p.ok("step", "reopen", id, "consolidate@t2", "--cascade", "--feedback", "remove broken")
	p.agent("consolidate@t2", `test -f broken || exit 3; rm broken`)
	p.step("awaiting_close", id, "consolidate@t2")
	worktree := get(getStep(p.ok("status", id), "consolidate@t2"), "worktree")
	if worktree == get(conflict, "error.details.worktree") || worktree == "" {
		t.Fatalf("repair must use its own worktree, got %q", worktree)
	}
	p.ok("step", "complete", id, "consolidate@t2")
	p.step("completed", id, "test@t2")
	if _, err := os.Stat(filepath.Join(main, "broken")); !os.IsNotExist(err) {
		t.Fatalf("broken file after repair: %v", err)
	}
	p.fails("attempts_used", "step", "reopen", id, "consolidate@t2", "--cascade", "--feedback", "one more repair")
}

func TestConsolidationStopPreservesWorkAndBudget(t *testing.T) {
	t.Parallel()
	for _, trial := range []struct{ action, policy string }{
		{"cancel", ""}, {"kill", ""}, {"cancel", authorPolicy}, {"kill", authorPolicy},
	} {
		name := trial.action
		if trial.policy == authorPolicy {
			name += "-author"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, id, main := parallelConflictProject(t, trial.policy)
			p.fails("join_conflict", "step", "complete", id, "implement@t2")
			p.agent("consolidate@t2", `echo partial > app.txt; touch "$FAKE/consolidator-ready"; exec sleep 60`)
			cmd := p.cmd("step", "run", id, "consolidate@t2")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			})
			waitFor(t, "consolidator wrote its partial solution", func() bool { return isThere(filepath.Join(p.fake, "consolidator-ready")) })
			used := "0"
			if trial.action == "cancel" {
				p.ok("cancel", id)
				p.ok("resume", id)
			} else {
				if err := cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				used = "1"
			}
			_ = cmd.Wait()
			step := getStep(p.ok("status", id), "consolidate@t2")
			want(t, "stopped consolidation", get(step, "status"), "failed")
			want(t, "attempts charged", get(step, "consolidation.attempts_used"), used)
			p.agent("consolidate@t2", `test "$(cat app.txt)" = partial || exit 3; echo solution > app.txt`)
			run := p.step("awaiting_close", id, "consolidate@t2")
			if trial.policy == authorPolicy {
				want(t, "continues after stop", get(run, "attempts.0.session_id")+get(run, "attempts.0.warning"), "c-1")
			}
			p.ok("step", "complete", id, "consolidate@t2")
			want(t, "retained solution closes", p.read(filepath.Join(main, "app.txt")), "solution\n")
		})
	}
}

func TestConsolidationAlternativesAndApproval(t *testing.T) {
	t.Parallel()
	p, id, _ := parallelConflictProject(t, "\n    consolidate: {agents: [{harness: opencode}, {harness: claude}]}")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	outside := p.folder("outside")
	p.agent("consolidate@t2", `NAME_FAIL=opencode; DENY_READ="`+outside+`/notes.txt"; RESULT='{"outcome":"needs_access","summary":"needs notes","findings":[]}'`)
	v := p.step("awaiting_approval", id, "consolidate@t2")
	want(t, "first alternative failed", get(v, "attempts.0.reason"), "agent_failed")
	want(t, "second alternative needs access", get(v, "attempts.1.harness"), "claude")
	want(t, "neither uses an attempt", get(getStep(p.ok("status", id), "consolidate@t2"), "consolidation.attempts_used"), "0")
	p.ok("step", "allow", id, "consolidate@t2", "--path", outside)
	p.agent("consolidate@t2", `echo solution > app.txt`)
	p.step("awaiting_close", id, "consolidate@t2")
	p.ok("step", "complete", id, "consolidate@t2")
}

func TestConsolidationSkipKeepsPatch(t *testing.T) {
	t.Parallel()
	p, id, main := parallelConflictProject(t, "")
	conflict := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `echo partial > app.txt`)
	p.step("awaiting_close", id, "consolidate@t2")
	p.ok("step", "skip", id, "consolidate@t2", "--reason", "leave it out")
	want(t, "writer skipped", p.status(id, "implement@t2"), "skipped")
	want(t, "check skipped", p.status(id, "test@t2"), "skipped")
	want(t, "earlier part stays on branch", p.read(filepath.Join(main, "app.txt")), "first\n")
	evidence := filepath.Dir(get(conflict, "error.details.agent_changes"))
	contains(t, "saved solution", p.read(filepath.Join(evidence, "by-hand.patch")), "+partial")
}

func TestConsolidationRecordsAResolutionThatMatchesTheBranch(t *testing.T) {
	t.Parallel()
	p, id, main := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `echo first > app.txt`)
	p.step("awaiting_close", id, "consolidate@t2")
	p.ok("step", "complete", id, "consolidate@t2")
	branch := p.git("-C", main, "branch", "--show-current")
	p.partHistory(branch, "t1", "t2")
	want(t, "accepted resolution has no tree changes", p.git("-C", main, "diff", "HEAD^", "HEAD"), "")
}

func TestConsolidationTimeoutStopsBeforeTheLastAlternative(t *testing.T) {
	t.Parallel()
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true\n    consolidate: {agents: [{harness: opencode}, {harness: claude}]}", 1)
	flow = strings.Replace(flow, "id: implement, type: agent", "id: implement, type: agent, timeout_seconds: 1", 1)
	p, _ := newParallel(t, flow, "")
	p.list(items("t1", "t2"))
	p.writer("t1", "echo first > app.txt")
	p.writer("t2", "echo second > app.txt")
	id, main, _ := p.startParts()
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent("consolidate@t2", `exec sleep 30`)
	run := p.step("failed", id, "consolidate@t2")
	want(t, "first attempt timed out", get(run, "attempts.0.reason"), "timeout")
	want(t, "alternative used the last attempt", get(run, "attempts.1.reason"), "timeout")
	p.fails("attempts_used", "step", "run", id, "consolidate@t2")
	p.ok("step", "allow", id, "consolidate@t2")
	run = p.step("failed", id, "consolidate@t2")
	want(t, "added attempt timed out", get(run, "attempts.0.reason"), "timeout")
	want(t, "no alternative after the last attempt", get(run, "attempts.1.reason"), "")
	want(t, "timeouts did not move the branch", p.read(filepath.Join(main, "app.txt")), "first\n")
}

func TestConsolidationUnmarkedFilesAndAgentCommit(t *testing.T) {
	t.Parallel()
	p := parallelFixture(t, "true")
	p.write("removed", "base\n")
	p.write("original", "line one\nline two\nline three\nbase\n")
	p.commit("unmarked and renamed paths")
	p.writer("t1", `rm removed; printf '\000first' > binary; mv original renamed; echo first >> renamed`)
	p.writer("t2", `echo second > removed; printf '\000second' > binary; mv original renamed; echo second >> renamed`)
	id, main, branch := p.startParts()
	p.step("awaiting_close", id, "implement@t2")
	p.item(id, "t1")
	failure := p.fails("join_conflict", "step", "complete", id, "implement@t2")
	contains(t, "unmarked files", get(failure, "error.details.without_marks"), "binary", "removed")
	p.agent("consolidate@t2", `echo kept > removed; printf '\000both' > binary; echo combined > renamed; git add binary removed renamed; git commit -qm temporary`)
	p.step("awaiting_close", id, "consolidate@t2")
	contains(t, "unmarked conflict explains both sides", p.prompt("consolidate@t2"), "removed has no marks: the branch deleted it and the part changed it.")
	p.partHistory(branch, "t1")
	p.ok("step", "complete", id, "consolidate@t2")
	want(t, "retained removed file", p.read(filepath.Join(main, "removed")), "kept\n")
	want(t, "combined binary", p.read(filepath.Join(main, "binary")), "\x00both")
	want(t, "resolved rename", p.read(filepath.Join(main, "renamed")), "combined\n")
	p.partHistory(branch, "t1", "t2")
}

func TestConsolidationAttemptBudget(t *testing.T) {
	t.Parallel()
	for _, trial := range []struct {
		name, policy string
		automatic    int
	}{
		{"default", "", 2},
		{"ask", "\n    consolidate: ask", 0},
	} {
		t.Run(trial.name, func(t *testing.T) {
			p, id, _ := parallelConflictProject(t, trial.policy)
			p.fails("join_conflict", "step", "complete", id, "implement@t2")
			p.agent("consolidate@t2", `RESULT='{"outcome":"fail","summary":"the plans contradict each other","findings":[]}'`)
			for i := 0; i < trial.automatic; i++ {
				p.step("failed", id, "consolidate@t2")
			}
			p.fails("attempts_used", "step", "run", id, "consolidate@t2")
			p.fails("invalid_argument", "step", "allow", id, "consolidate@t2", "--path", ".")
			p.ok("step", "allow", id, "consolidate@t2")
			p.fails("invalid_state", "step", "allow", id, "consolidate@t2")
			p.step("failed", id, "consolidate@t2")
			p.fails("attempts_used", "step", "run", id, "consolidate@t2")
			// The failed attempts left work: rewriting the writer lists it.
			p.fails("cascade_required", "step", "reopen", id, "implement@t2")
			p.ok("step", "reopen", id, "implement@t2", "--cascade")
			want(t, "consolidation waits after reopening writer", p.status(id, "consolidate@t2"), "pending")
		})
	}
}

func TestConsolidationWaitsAndSkipsCleanJoin(t *testing.T) {
	t.Parallel()
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true", 1)
	flow = strings.Replace(flow, "      - {id: test,", "      - {id: finish_part, type: agent, agents: [{harness: claude}], instructions: steps/implement.md, depends_on: [implement]}\n      - {id: test,", 1)
	p, _ := newParallel(t, flow, "")
	p.list(`{"items":[{"id":"t1","title":"First","details":"Write first"},{"id":"t2","title":"Second","details":"Depends on first","after":["t1"]}]}`)
	p.writer("t1", "touch clean.txt")
	p.writer("t2", "touch second.txt")
	id, _, _ := p.start()
	p.closed(id, "specify")
	want(t, "consolidation waits", p.status(id, "consolidate@t1"), "pending")
	lacks(t, "waiting consolidation is not ready", get(p.ok("status", id), "ready"), "consolidate@t1")
	p.fails("invalid_state", "step", "run", id, "consolidate@t1")
	p.fails("invalid_state", "step", "skip", id, "consolidate@t1", "--reason", "no conflict")
	p.closed(id, "implement@t1")
	want(t, "still waiting for the final writer", p.status(id, "consolidate@t1"), "pending")
	p.closed(id, "finish_part@t1")
	state, reason := stepState(t, p, id, "consolidate@t1")
	want(t, "clean join", state, "skipped")
	want(t, "clean join reason", reason, "joined without a conflict")
	p.step("completed", id, "test@t1")
	p.step("awaiting_close", id, "implement@t2")
	lacks(t, "cleanly joined item is available to its dependents", p.prompt("implement@t2"), "The part t1 was left out.")
}

// twoWritersFlow repeats two writing steps for each item of its list.
func twoWritersFlow() string {
	flow := strings.Replace(itemsFlow, "for_each: tasks.json", "for_each: tasks.json\n    parallel: true", 1)
	return strings.Replace(flow, "      - {id: test,",
		"      - {id: finish_part, type: agent, agents: [{harness: claude}], instructions: steps/implement.md, depends_on: [implement]}\n      - {id: test,", 1)
}

// twoWriterProject prepares a parallel project whose items have two writers,
// with the given work for the writers of the second item.
func twoWriterProject(t *testing.T, implementWork, finishWork string, policy ...string) (*proj, string, string) {
	t.Helper()
	p := newProject(t, strings.Replace(twoWritersFlow(), "parallel: true", "parallel: true"+strings.Join(policy, ""), 1))
	p.list(items("t1", "t2"))
	p.writer("t1", "echo first > app.txt")
	p.agent("finish_part@t1", "echo first-done > first.txt")
	p.writer("t2", implementWork)
	p.agent("finish_part@t2", finishWork)
	id, main, _ := p.start()
	p.closed(id, "specify")
	return p, id, main
}

// twoWriterItem closes both writers of an item and runs its check.
func (p *proj) twoWriterItem(id, item string) {
	p.t.Helper()
	p.closed(id, "implement@"+item)
	p.closed(id, "finish_part@"+item)
	p.step("completed", id, "test@"+item)
}

// TestConsolidationTwoWritersDecideTogether checks that the consolidation step
// is decided from the present closes of all its writers, whatever their order.
func TestConsolidationTwoWritersDecideTogether(t *testing.T) {
	t.Parallel()
	const k = "consolidate@t2"
	for _, place := range []string{"first", "second", "both", "none"} {
		for _, solver := range []string{"agent", "hand"} {
			if place == "none" && solver == "hand" {
				continue // nothing to solve
			}
			t.Run(place+" solved by "+solver, func(t *testing.T) {
				t.Parallel()
				implementWork, finishWork := "echo own > own.txt", "echo second-note > app.txt"
				if place == "first" || place == "both" {
					implementWork = "echo second > app.txt"
				}
				if place == "first" {
					finishWork = "echo note > second.txt"
				}
				p, id, main := twoWriterProject(t, implementWork, finishWork)
				solve := func(conflict obj, writer string) {
					if solver == "hand" {
						p.write(filepath.Join(get(conflict, "error.details.worktree"), "app.txt"), "by hand\n")
						p.ok("step", "complete", id, writer, "--accept-changes")
					} else {
						p.agent(k, `echo solution > app.txt`)
						p.closed(id, k)
					}
				}
				if place == "first" || place == "both" {
					// The first writer runs before the earlier item joins.
					p.step("awaiting_close", id, "implement@t2")
					p.twoWriterItem(id, "t1")
					solve(p.fails("join_conflict", "step", "complete", id, "implement@t2"), "implement@t2")
				} else {
					p.twoWriterItem(id, "t1")
					p.closed(id, "implement@t2")
				}
				if place == "second" || place == "both" {
					p.step("awaiting_close", id, "finish_part@t2")
					p.outsideCommit(main, "app.txt", "outside edit")
					solve(p.fails("join_conflict", "step", "complete", id, "finish_part@t2"), "finish_part@t2")
				} else {
					p.closed(id, "finish_part@t2")
				}
				status, reason := stepState(t, p, id, k)
				switch {
				case place == "none":
					want(t, "clean join", status, "skipped")
					want(t, "no conflict", reason, "joined without a conflict")
				case solver == "agent":
					want(t, "consolidation completed", status, "completed")
				default:
					want(t, "solved by hand", status, "skipped")
					want(t, "manual join", reason, "solved by hand")
				}
				p.step("completed", id, "test@t2")
				want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
			})
		}
	}
}

// Writing again one writer of an item must not undo the decision about the
// other writers' work, and rewriting the part that the consolidation solved
// resets it, listed like any other step that has work.
func TestConsolidationTwoWritersWorkWrittenAgain(t *testing.T) {
	t.Parallel()
	const k = "consolidate@t2"
	p, id, _ := twoWriterProject(t, "echo second > app.txt", "echo note > second.txt")
	p.step("awaiting_close", id, "implement@t2")
	p.twoWriterItem(id, "t1")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent(k, `echo solution > app.txt`)
	p.closed(id, k)
	p.closed(id, "finish_part@t2")
	want(t, "first writer solved", p.status(id, k), "completed")

	// The other writer's work, written again.
	p.ok("step", "reopen", id, "finish_part@t2", "--feedback", "rewrite the note")
	p.agent("finish_part@t2", "echo revised > second.txt")
	p.consolidationNext(id, "run", "finish_part@t2", "")
	p.consolidationNext(id, "complete", "finish_part@t2", "")
	want(t, "decision survives another writer", p.status(id, k), "completed")

	// The part that the consolidation solved, written again.
	res := p.fails("cascade_required", "step", "reopen", id, "implement@t2", "--feedback", "rewrite the work")
	contains(t, "consolidation listed", get(res, "error.details.affected"), k)
	r := p.ok("step", "reopen", id, "implement@t2", "--cascade", "--feedback", "rewrite the work")
	contains(t, "consolidation in reset", get(r, "reset"), k)
	// The second writer depends on the first: the cascade reset it too.
	p.writer("t2", "echo revised > app.txt")
	p.agent("finish_part@t2", "echo revised-note > second.txt")
	p.consolidationNext(id, "run", "implement@t2", "")
	p.consolidationNext(id, "complete", "implement@t2", "")
	p.consolidationNext(id, "run", "finish_part@t2", "")
	p.consolidationNext(id, "complete", "finish_part@t2", "")
	state, reason := stepState(t, p, id, k)
	want(t, "solved part rewritten", state, "skipped")
	want(t, "clean join", reason, "joined without a conflict")
	p.step("completed", id, "test@t2")
	want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
}

// Rewriting the first writer also rewrites the second, which depends on it, so
// a solution of the second one is discarded and listed.
func TestConsolidationTwoWritersCascadeRewritesSolved(t *testing.T) {
	t.Parallel()
	const k = "consolidate@t2"
	p, id, main := twoWriterProject(t, "echo own > own.txt", "echo second-note > app.txt")
	p.twoWriterItem(id, "t1")
	p.closed(id, "implement@t2")
	p.step("awaiting_close", id, "finish_part@t2")
	p.outsideCommit(main, "app.txt", "outside edit")
	p.fails("join_conflict", "step", "complete", id, "finish_part@t2")
	p.agent(k, `echo solution > app.txt`)
	p.closed(id, k)
	res := p.fails("cascade_required", "step", "reopen", id, "implement@t2", "--feedback", "rewrite the work")
	contains(t, "consolidation listed", get(res, "error.details.affected"), k)
	r := p.ok("step", "reopen", id, "implement@t2", "--cascade", "--feedback", "rewrite the work")
	contains(t, "consolidation in reset", get(r, "reset"), k)
	status, _ := stepState(t, p, id, k)
	want(t, "consolidation reset", status, "pending")
}

// A list made again with the same work keeps the decision of an item with
// several writers, and the item still reaches its check.
func TestConsolidationTwoWritersListMadeAgain(t *testing.T) {
	t.Parallel()
	const k = "consolidate@t2"
	p, id, _ := twoWriterProject(t, "echo second > app.txt", "echo note > second.txt")
	p.step("awaiting_close", id, "implement@t2")
	p.twoWriterItem(id, "t1")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent(k, `echo solution > app.txt`)
	p.closed(id, k)
	p.closed(id, "finish_part@t2")
	want(t, "first writer solved", p.status(id, k), "completed")
	p.ok("step", "reopen", id, "specify", "--cascade", "--feedback", "remake the list")
	p.list(items("t1=", "t2="))
	p.consolidationNext(id, "run", "specify", "")
	p.consolidationNext(id, "complete", "specify", "")
	want(t, "writer restored", p.status(id, "implement@t2"), "completed")
	want(t, "second writer restored", p.status(id, "finish_part@t2"), "completed")
	want(t, "decision kept by relist", p.status(id, k), "completed")
	p.step("completed", id, "test@t2")
	want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
}

// The reviewer's sequence: the consolidation solves the first writer, the
// second joins cleanly, a failed check is repaired through the consolidation,
// and its repair is about the writer that it solved.
func TestConsolidationTwoWritersRepairAfterCleanJoin(t *testing.T) {
	t.Parallel()
	const k = "consolidate@t2"
	p, id, main := twoWriterProject(t, "echo second > app.txt", "echo note > second.txt")
	p.step("awaiting_close", id, "implement@t2")
	p.twoWriterItem(id, "t1")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent(k, `echo solution > app.txt; touch broken`)
	p.closed(id, k)
	p.closed(id, "finish_part@t2")
	want(t, "consolidation stays completed", p.status(id, k), "completed")
	p.step("failed", id, "test@t2")
	contains(t, "repair suggested", get(p.ok("status", id), "next"), k)
	p.ok("step", "reopen", id, k, "--cascade", "--feedback", "remove the broken file")
	want(t, "repair about the solved writer", get(getStep(p.ok("status", id), k), "consolidation.step"), "implement@t2")
	p.agent(k, `test -f broken || exit 3; rm broken`)
	p.step("awaiting_close", id, k)
	p.ok("step", "complete", id, k)
	p.step("completed", id, "test@t2")
	if _, err := os.Stat(filepath.Join(main, "broken")); !os.IsNotExist(err) {
		t.Fatalf("broken file after repair: %v", err)
	}
	want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
}

// A repair request for work that is still present survives the other writer's
// work being written again and joining cleanly.
func TestConsolidationTwoWritersKeepRepairOnOtherClose(t *testing.T) {
	t.Parallel()
	for _, join := range []string{"clean", "hand", "agent", "retry", "failed then hand"} {
		t.Run(join, func(t *testing.T) {
			t.Parallel()
			checkRepairOnOtherClose(t, join)
		})
	}
}

func checkRepairOnOtherClose(t *testing.T, join string) {
	const k = "consolidate@t2"
	p, id, main := twoWriterProject(t, "echo second > app.txt", "echo note > second.txt")
	p.step("awaiting_close", id, "implement@t2")
	p.twoWriterItem(id, "t1")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent(k, `echo solution > app.txt; touch broken`)
	p.consolidationNext(id, "run", k, "")
	p.consolidationNext(id, "complete", k, "")
	p.closed(id, "finish_part@t2")
	p.consolidationNext(id, "run", "test@t2", "")
	p.consolidationNext(id, "reopen", k, "remove the broken file")
	// The other writer's work is written again while the repair waits.
	p.ok("step", "reopen", id, "finish_part@t2", "--cascade", "--feedback", "rewrite the note")
	const second = "finish_part@t2"
	p.agent(second, "echo revised > second.txt")
	p.step("awaiting_close", id, second)
	if join == "clean" {
		p.ok("step", "complete", id, second)
	} else {
		p.outsideCommit(main, "second.txt", "outside")
		conflict := p.fails("join_conflict", "step", "complete", id, second)
		switch join {
		case "agent":
			p.agent(k, "echo joint > second.txt")
			p.consolidationNext(id, "run", k, "")
			p.consolidationNext(id, "complete", k, "")
		case "retry":
			p.outsideCommit(main, "second.txt", "revised")
			p.consolidationNext(id, "complete", second, "")
		default:
			if join == "failed then hand" {
				p.agent(k, `RESULT='{"outcome":"fail","summary":"need help","findings":[]}'`)
				p.consolidationNext(id, "run", k, "")
				p.consolidationNext(id, "allow", k, "")
			}
			p.write(filepath.Join(get(conflict, "error.details.worktree"), "second.txt"), "joint\n")
			p.ok("step", "complete", id, second, "--accept-changes")
		}
	}
	status, reason := stepState(t, p, id, k)
	want(t, "repair request kept", status, "pending")
	want(t, "still reopened", reason, "reopened")
	p.agent(k, `test -f broken || exit 3; rm broken`)
	if join == "agent" {
		p.consolidationNext(id, "allow", k, "")
	}
	p.consolidationNext(id, "run", k, "")
	contains(t, "feedback kept", p.prompt(k), "remove the broken file")
	p.consolidationNext(id, "complete", k, "")
	p.consolidationNext(id, "run", "test@t2", "")
	if _, err := os.Stat(filepath.Join(main, "broken")); !os.IsNotExist(err) {
		t.Fatalf("broken file after repair: %v", err)
	}
	want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
}

func (p *proj) consolidationNext(id, action, step, feedback string) {
	p.t.Helper()
	status := p.ok("status", id)
	first := get(status, "next.0")
	args := strings.Fields(strings.ReplaceAll(first, "<text>", "FEEDBACK"))
	if len(args) < 5 || !slices.Equal(args[:5], []string{"haro", "step", action, id, step}) {
		p.t.Fatalf("want %s %s as first action, got %s", action, step, get(status, "next"))
	}
	for i, arg := range args {
		if arg == "FEEDBACK" {
			args[i] = feedback
		}
	}
	p.ok(args[1:]...)
	if slices.Contains(args, "--detach") {
		// A test may expect the agent to report a failure, never another end.
		v := p.ok("step", "wait", id, step)
		if status, reason := get(v, "status"), get(v, "last_attempt.reason"); status == "running" || status == "failed" && reason != "reported_failure" && reason != "command_failed" {
			p.t.Fatalf("%s ended as %s: %s", step, status, dump(v["last_attempt"]))
		}
	}
}

func TestConsolidationTwoWritersReplacesStaleRepair(t *testing.T) {
	t.Parallel()
	const k, first, second = "consolidate@t2", "implement@t2", "finish_part@t2"
	p, id, main := twoWriterProject(t, "echo second > app.txt", "echo note > second.txt")
	p.step("awaiting_close", id, first)
	p.twoWriterItem(id, "t1")
	p.fails("join_conflict", "step", "complete", id, first)
	p.agent(k, "echo joint > app.txt; touch broken")
	p.closed(id, k)
	p.step("awaiting_close", id, second)
	p.outsideCommit(main, "second.txt", "outside")
	p.fails("join_conflict", "step", "complete", id, second)
	p.agent(k, "echo joint > second.txt")
	p.closed(id, k)
	p.consolidationNext(id, "run", "test@t2", "")
	p.consolidationNext(id, "allow", k, "")
	p.consolidationNext(id, "reopen", k, "feedback for the second writer")
	p.ok("step", "reopen", id, second, "--cascade", "--feedback", "rewrite the note")
	p.agent(second, "echo revised > second.txt")
	p.consolidationNext(id, "run", second, "")
	p.consolidationNext(id, "complete", second, "")
	p.consolidationNext(id, "run", "test@t2", "")
	p.consolidationNext(id, "reopen", k, "feedback for the first writer")
	want(t, "repair is about the remaining solution", get(getStep(p.ok("status", id), k), "consolidation.step"), first)
	p.agent(k, "rm broken")
	p.consolidationNext(id, "run", k, "")
	contains(t, "new repair feedback", p.prompt(k), "feedback for the first writer")
	p.consolidationNext(id, "complete", k, "")
	p.consolidationNext(id, "run", "test@t2", "")
	want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
}

// Reopening a writer lists a consolidation step that awaits close on a repair,
// like any other step whose work the reopen discards.
func TestConsolidationReopenWriterListsAwaitingRepair(t *testing.T) {
	t.Parallel()
	const k = "consolidate@t2"
	p, id, _ := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent(k, `echo solution > app.txt; touch broken`)
	p.closed(id, k)
	p.step("failed", id, "test@t2")
	p.ok("step", "reopen", id, k, "--cascade", "--feedback", "remove the broken file")
	p.agent(k, `rm broken`)
	p.step("awaiting_close", id, k)
	res := p.fails("cascade_required", "step", "reopen", id, "implement@t2", "--feedback", "rewrite it")
	contains(t, "consolidation listed", get(res, "error.details.affected"), k)
	r := p.ok("step", "reopen", id, "implement@t2", "--cascade", "--feedback", "rewrite it")
	contains(t, "consolidation in reset", get(r, "reset"), k)
	status, _ := stepState(t, p, id, k)
	want(t, "repair reset", status, "pending")
	p.writer("t2", "rm broken; echo revised > app.txt")
	p.item(id, "t2")
	state, reason := stepState(t, p, id, k)
	want(t, "consolidation skipped", state, "skipped")
	want(t, "clean join", reason, "joined without a conflict")
	want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
}

// Closing the writer over the draft of a failed attempt explains whose draft
// it is, and accepting it unchanged keeps the agent as its author.
func TestConsolidationAcceptsAFailedDraft(t *testing.T) {
	t.Parallel()
	const k = "consolidate@t2"
	p, id, main := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent(k, `echo solution > app.txt; RESULT='{"outcome":"fail","summary":"not sure about it","findings":[]}'`)
	p.step("failed", id, k)
	time.Sleep(time.Second) // A new snapshot of the same tree can have a different commit ID.
	draft := p.fails("agent_draft", "step", "complete", id, "implement@t2")
	contains(t, "draft explained", get(draft, "error.message"), "draft", "haro step run "+id+" "+k)
	contains(t, "files of the draft", get(draft, "error.details.files"), "app.txt")
	p.ok("step", "complete", id, "implement@t2", "--accept-changes")
	want(t, "writer closed", p.status(id, "implement@t2"), "completed")
	want(t, "consolidator completed", p.status(id, k), "completed")
	want(t, "draft on the branch", p.read(filepath.Join(main, "app.txt")), "solution\n")
	writer := getStep(p.ok("report", id), "implement@t2")
	want(t, "the agent wrote it", get(writer, "joined"), "consolidated")
	want(t, "joined by", get(writer, "joined_by"), k)
	contains(t, "trailer", p.git("-C", main, "log", "-1", "--format=%B"), "Haro-Consolidated-By: "+k)
	p.step("completed", id, "test@t2")
	want(t, "execution finishes", get(p.closed(id, "verify"), "execution.status"), "completed")
}

func TestConsolidationAttributesAcceptedEdits(t *testing.T) {
	t.Parallel()
	const k, w = "consolidate@t2", "implement@t2"
	for _, agentWrites := range []bool{false, true} {
		name := "user only"
		if agentWrites {
			name = "agent and user"
		}
		t.Run(name, func(t *testing.T) {
			p, id, main := parallelConflictProject(t, "")
			conflict := p.fails("join_conflict", "step", "complete", id, w)
			folder := get(conflict, "error.details.worktree")
			p.write(filepath.Join(folder, "app.txt"), "user's solution\n")
			work := ":"
			if agentWrites {
				work = "echo addition > agent.txt"
			}
			p.agent(k, work+`; RESULT='{"outcome":"fail","summary":"check the draft","findings":[]}'`)
			want(t, "attempt ends", get(p.ok("step", "run", id, k, "--accept-changes"), "status"), "failed")
			if agentWrites {
				p.fails("agent_draft", "step", "complete", id, w)
			} else {
				p.fails("join_conflict", "step", "complete", id, w)
			}
			p.ok("step", "complete", id, w, "--accept-changes")
			writer := getStep(p.ok("report", id), w)
			want(t, "user edited", get(writer, "joined"), "by_hand")
			by := ""
			if agentWrites {
				by = k
			}
			want(t, "agent's contribution", get(writer, "joined_by"), by)
			message := p.git("-C", main, "log", "-1", "--format=%B")
			if agentWrites {
				contains(t, "trailer", message, "Haro-Consolidated-By: "+k)
			} else {
				lacks(t, "no trailer", message, "Haro-Consolidated-By:")
			}
		})
	}
}

func TestConsolidationAttributesEditsAfterAttempt(t *testing.T) {
	t.Parallel()
	const k, w = "consolidate@t2", "implement@t2"
	for _, keepAgent := range []bool{false, true} {
		name := "replaced agent changes"
		if keepAgent {
			name = "kept agent changes"
		}
		t.Run(name, func(t *testing.T) {
			p, id, main := parallelConflictProject(t, "")
			conflict := p.fails("join_conflict", "step", "complete", id, w)
			folder := get(conflict, "error.details.worktree")
			p.write(filepath.Join(folder, "app.txt"), "user's solution\n")
			p.agent(k, "echo addition > agent.txt")
			p.step("awaiting_close", id, k, "--accept-changes")
			p.write(filepath.Join(folder, "note.txt"), "user's addition\n")
			if !keepAgent {
				if err := os.Remove(filepath.Join(folder, "agent.txt")); err != nil {
					t.Fatal(err)
				}
			}
			p.fails("changed_by_hand", "step", "complete", id, k)
			p.ok("step", "complete", id, k, "--accept-changes")
			writer := getStep(p.ok("report", id), w)
			want(t, "user edited", get(writer, "joined"), "by_hand")
			message := p.git("-C", main, "log", "-1", "--format=%B")
			if keepAgent {
				want(t, "agent contribution kept", get(writer, "joined_by"), k)
				contains(t, "agent trailer", message, "Haro-Consolidated-By: "+k)
			} else {
				want(t, "agent contribution removed", get(writer, "joined_by"), "")
				lacks(t, "agent trailer", message, "Haro-Consolidated-By:")
			}
		})
	}
}
