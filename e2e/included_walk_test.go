//go:build !windows

package e2e

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The walks drive executions with two parallel included workflows through
// random reopens, outside commits, hand edits and skips, following Haro's own
// advice. After every operation the same invariants hold: next still offers a
// step command that Haro accepts, no written work disappears, authors and
// feedback are kept, the later child's commands, consolidators and joins
// respect the earlier child's turn, and the branch ends with the work of every
// unit that was not left out.
func TestIncludedChildrenWalk(t *testing.T) {
	t.Parallel()
	for _, seed := range walkSeeds(t, "HARO_INCLUDED_CHILDREN_WALK_SEEDS", 0, 3) {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			walkIncludedChildren(t, seed)
		})
	}
}

func TestIncludedListsWalk(t *testing.T) {
	t.Parallel()
	for _, seed := range walkSeeds(t, "HARO_INCLUDED_LISTS_WALK_SEEDS", 0) {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			walkIncludedLists(t, seed)
		})
	}
}

func walkSeeds(t *testing.T, variable string, fixed ...int) []int {
	t.Helper()
	if value := os.Getenv(variable); value != "" {
		count, err := strconv.Atoi(value)
		if err != nil || count < 1 {
			t.Fatalf("invalid seed count %q", value)
		}
		seeds := make([]int, count)
		for i := range seeds {
			seeds[i] = i
		}
		return seeds
	}
	return fixed
}

// includedWalk holds the state and the per-scenario maps of one walk.
type includedWalk struct {
	author bool
	t      *testing.T
	p      *proj
	id     string
	main   string
	branch string
	sync   string
	random *rand.Rand
	turn   int

	trace    []string
	feedback map[string]string // step -> feedback that its next run must see
	written  map[string]string // solution line -> author
	checked  map[string]bool   // commits whose attribution was verified
	started  map[string]int    // how many times a step was started through next

	consolidatorOf map[string]string // writer -> the consolidator that solves it
	fixOf          map[string]string // failed check -> writer to fix when no repair is offered
	pair           []string          // two starts that the walk begins together, mid-run
	rescript       map[string]string // script for a repeated start of a writer

	leaveOutAttempt bool // the seed wants to leave one unit out
	leftOut         map[string]bool
	blocked         string          // step waiting for the release file, if any
	blockPair       bool            // the first start of the pair waits for the release file
	joinedAt        map[string]bool // commits already checked for their order
}

func (w *includedWalk) run(action, step string, flags ...string) {
	w.t.Helper()
	args := append([]string{"step", action, w.id, step}, flags...)
	w.trace = append(w.trace, strings.Join(args, " "))
	author := w.author && action == "run" && strings.HasPrefix(step, "b.") && w.kFor(step) == step
	writer := ""
	if author {
		writer = get(getStep(w.p.ok("status", w.id), step), "consolidation.step")
	}
	v, exit := w.p.haro(args...)
	if exit != 0 && get(v, "error.code") != "join_conflict" {
		w.t.Fatalf("action refused: %s", dump(v))
	}
	if s := get(v, "status"); s != "" && s != "running" {
		w.trace[len(w.trace)-1] += " -> " + s
		if r := get(v, "reason"); r != "" {
			w.trace[len(w.trace)-1] += " (" + r + ")"
		}
		if r := get(v, "result.summary"); r != "" {
			w.trace[len(w.trace)-1] += " [" + r + "]"
		}
	}
	if i := slices.Index(flags, "--feedback"); action == "reopen" && i >= 0 {
		w.feedback[step] = flags[i+1]
	}
	if action == "run" && w.feedback[step] != "" {
		// A command has no agent prompt; every other step shows the feedback.
		if _, isCheck := w.fixOf[step]; !isCheck {
			contains(w.t, "reopen feedback in prompt", w.p.prompt(step), w.feedback[step])
		}
		delete(w.feedback, step)
	}
	if author {
		checkAuthorContinuation(w.t, w.p, w.id, step, writer, v)
	}
}

// write records a solution line and, with a folder, adds it to shared.txt there.
func (w *includedWalk) write(folder, author string) string {
	name := fmt.Sprintf("walk-%s-%d.txt", author, len(w.trace))
	w.written[name] = author
	if folder != "" {
		w.p.addSolutionLine(folder, author, name)
	}
	return name
}

func (w *includedWalk) outside(file string) {
	w.trace = append(w.trace, "outside commit to "+file)
	line := fmt.Sprintf("outside-%d", len(w.trace))
	w.p.write(filepath.Join(w.main, file), line+"\n")
	w.p.addSolutionLine(w.main, "outside", line)
	w.p.git("-C", w.main, "add", "--", file, "shared.txt")
	w.p.git("-C", w.main, "commit", "-qm", line)
}

// handEdit adds the user's line to a conflicted writer's folder and sometimes
// closes it by hand. While its consolidator holds the folder, closing the
// consolidator accepts the same edits.
func (w *includedWalk) handEdit(status obj, step string, accept bool) {
	w.trace = append(w.trace, "hand edit on "+step)
	def := getStep(status, step)
	folder := get(def, "worktree")
	w.write(folder, "user")
	w.p.write(filepath.Join(folder, get(def, "conflicts.0")), "hand solution\n")
	// The later child cannot close anything while the earlier one is unfinished.
	if accept && (strings.HasPrefix(step, "b.") || unfinished(status, "b.") == "") {
		target := step
		if k := w.kFor(step); k != "" && k != step && get(getStep(status, k), "status") == "awaiting_close" {
			target = k
		}
		w.run("complete", target, "--accept-changes")
	}
}

// verify checks the invariants that must hold after every operation. It only
// reads the state it is given, except for the attribution of new commits.
func (w *includedWalk) verify(status obj) {
	w.t.Helper()
	if len(w.written) > 0 {
		history := w.p.git("log", "--format=", "-p", w.branch, "--", "shared.txt")
		patches := walkPatches(w.t, w.p, w.id)
		for name := range w.written {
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
				w.t.Errorf("%s disappeared from the branch, worktrees and patches", name)
			}
		}
	}
	w.joinOrder(status)
	if earlier := unfinished(status, "b."); earlier != "" {
		ready, _ := status["ready"].([]any)
		for _, entry := range status["steps"].([]any) {
			step := get(entry, "id")
			if w.requiresEarlierChild(step) && (slices.Contains(ready, any(step)) || offers(status, step)) {
				w.t.Fatalf("%s can start while %s is unfinished", step, earlier)
			}
		}
	}
	for writer, k := range w.consolidatorOf {
		w.checkAttribution(status, writer, k)
	}
	for _, k := range w.consolidatorOf {
		w.checkAttribution(status, k, "")
	}
}

func (w *includedWalk) requiresEarlierChild(step string) bool {
	return strings.HasPrefix(step, "c.") &&
		(w.fixOf[step] != "" || w.kFor(step) == step || strings.HasPrefix(step, "c.prepare@"))
}

// joinOrder checks that a new commit of the later child appears only while
// everything of the earlier one is completed or left out. Earlier work that is
// reopened afterwards joins on top, so only new commits say anything.
func (w *includedWalk) joinOrder(status obj) {
	w.t.Helper()
	for _, line := range strings.Split(w.p.git("log", "--format=%H %s", "main.."+w.branch), "\n") {
		commit, subject, _ := strings.Cut(line, " ")
		if !strings.HasPrefix(subject, "haro(flow): c.") || w.joinedAt[commit] {
			continue
		}
		w.joinedAt[commit] = true
		if step := unfinished(status, "b."); step != "" {
			w.t.Errorf("%q joined while %s was unfinished", subject, step)
		}
	}
}

// unfinished names a step of one child that is neither completed nor left out.
func unfinished(status obj, prefix string) string {
	for _, step := range status["steps"].([]any) {
		id, state := get(step, "id"), get(step, "status")
		if strings.HasPrefix(id, prefix) && state != "completed" && state != "skipped" {
			return id
		}
	}
	return ""
}

// checkAttribution checks the report, the trailer and the consolidation
// attribution of a closed part's commit once.
func (w *includedWalk) checkAttribution(status obj, step, k string) {
	w.t.Helper()
	commit := get(getStep(status, step), "commit")
	if commit == "" || w.checked[commit] {
		return
	}
	w.checked[commit] = true
	diff := w.p.git("show", "--format=", commit, "--", "shared.txt")
	var agent, user bool
	for name, author := range w.written {
		if strings.Contains(diff, "\n+"+name+"\n") || strings.HasSuffix(diff, "\n+"+name) {
			agent = agent || author == "agent"
			user = user || author == "user"
		}
	}
	joined, by := "consolidated", ""
	switch {
	case k == "":
		// A repair is its own part: the report reserves joined for the writers.
		joined = ""
	case !agent && !user:
		return
	case user:
		joined = "by_hand"
	}
	if agent && k != "" {
		by = k
	}
	report := getStep(w.p.ok("report", w.id), step)
	want(w.t, "joined for "+step, get(report, "joined"), joined)
	want(w.t, "joined_by for "+step, get(report, "joined_by"), by)
	message := w.p.git("show", "-s", "--format=%B", commit)
	contains(w.t, "step trailer for "+step, message, "Haro-Step: "+step)
	if strings.Contains(message, "Haro-Consolidated-By: "+k) != (by != "") {
		w.t.Errorf("unexpected attribution in commit %s: %s", commit, message)
	}
}

// firstAction returns the first offered line that is a step command the walk
// can take. Waiting and cancelling are advice about running steps, not actions.
func firstAction(status obj) []string {
	for i := 0; ; i++ {
		line := get(status, "next."+strconv.Itoa(i))
		if line == "" {
			return nil
		}
		args := strings.Fields(strings.ReplaceAll(line, "<text>", "walk"))
		if len(args) > 4 && args[1] == "step" && args[2] != "wait" && args[2] != "cancel" {
			return args
		}
	}
}

// offers checks whether next offers starting a step.
func offers(status obj, step string) bool {
	for i := 0; ; i++ {
		line := get(status, "next."+strconv.Itoa(i))
		if line == "" {
			return false
		}
		args := strings.Fields(line)
		if len(args) > 4 && args[1] == "step" && args[2] == "run" && args[4] == step {
			return true
		}
	}
}

// kFor names the consolidator that solves a part: the step itself when it is
// one, and nothing for steps that are no parts.
func (w *includedWalk) kFor(step string) string {
	if k, ok := w.consolidatorOf[step]; ok {
		return k
	}
	for _, k := range w.consolidatorOf {
		if k == step {
			return step
		}
	}
	return ""
}

// take installs the script for a repeated start or for a consolidation step,
// then runs the first offered step command and checks that Haro accepts it.
func (w *includedWalk) take(status obj) {
	w.t.Helper()
	args := firstAction(status)
	if args == nil {
		w.t.Fatalf("no actionable next: %s", dump(status))
	}
	action, step := args[2], args[4]
	if action == "run" && w.requiresEarlierChild(step) {
		if earlier := unfinished(status, "b."); earlier != "" {
			w.t.Fatalf("starting %s while %s is unfinished", step, earlier)
		}
	}
	flags := slices.DeleteFunc(args[5:], func(flag string) bool { return flag == "--detach" })
	if action == "reopen" && step == "<step" {
		// No consolidation repair exists: fix the writer of the failed check.
		step = w.failedCheckWriter(status)
		flags = []string{"--cascade", "--feedback", "walk"}
	}
	if action == "run" && step != "<step" {
		switch {
		case w.kFor(step) == step:
			w.p.agent(step, w.consolidatorScript(status, step))
		case w.started[step] > 0 && w.rescript[step] != "":
			// A repeated writer clears the failed check of its child.
			w.p.agent(step, w.rescript[step])
		}
	}
	w.run(action, step, flags...)
	if action == "run" {
		w.started[step]++
	}
}

// consolidatorScript writes the agent's solution in the writer's marked folder.
// The line keeps the walk's accounting, the file resolves the conflict and the
// removal repairs a failed check. Early turns may fail on purpose.
func (w *includedWalk) consolidatorScript(status obj, k string) string {
	writer := get(getStep(status, k), "consolidation.step")
	file := get(getStep(status, writer), "conflicts.0")
	if file == "" {
		file = "app.txt"
	}
	view := getStep(status, k)
	if w.turn < 12 && get(view, "consolidation.attempts_used") == "0" && w.random.IntN(5) == 0 {
		return `RESULT='{"outcome":"fail","summary":"walk failure","findings":[]}'`
	}
	return agentSolutionLine(w.write("", "agent")) + "; echo agent-solution > " + file +
		"; rm -f broken-b broken-c"
}

// release unblocks the detached writer the walk stopped on purpose. The wait
// accepts a failure: the step may have run out of its own patience.
func (w *includedWalk) release() {
	w.trace = append(w.trace, "release "+w.blocked)
	w.p.write(filepath.Join(w.sync, "release"), "")
	blocked := w.blocked
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if state := w.state(blocked); state == "awaiting_close" || state == "failed" {
			w.blocked = ""
			return
		}
	}
	w.t.Fatalf("%s did not stop after the release", blocked)
}

func (w *includedWalk) state(step string) string { return w.p.status(w.id, step) }

// mutual makes a script that proves two steps run at the same time: each waits
// for the other's marker, so a serial start ends in a failed step.
func (w *includedWalk) mutual(script, self, other string) string {
	return `touch "` + filepath.Join(w.sync, self) + `"; i=0; while [ ! -f "` +
		filepath.Join(w.sync, other) + `" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done; test -f "` +
		filepath.Join(w.sync, other) + `" || exit 3; ` + script
}

// block wraps a script so the walk can act while the step runs.
func (w *includedWalk) block(script string) string {
	return `i=0; while [ ! -f "` + filepath.Join(w.sync, "release") +
		`" ] && [ $i -lt 400 ]; do i=$((i+1)); sleep 0.05; done; test -f "` +
		filepath.Join(w.sync, "release") + `" || exit 3; ` + script
}

// finish asserts the state the walk must end in.
func (w *includedWalk) finish(status obj, work map[string]string) {
	w.t.Helper()
	if get(status, "status") != "completed" {
		w.t.Fatalf("execution did not finish: %s", dump(status))
	}
	w.verify(status)
	tree := strings.Split(w.p.git("ls-tree", "--name-only", w.branch), "\n")
	for step, file := range work {
		if w.leftOut[step] || w.leftOut[strings.SplitN(step, ".", 2)[0]] {
			if slices.Contains(tree, file) {
				w.t.Errorf("%s joined although its unit was left out", step)
			}
			continue
		}
		if !slices.Contains(tree, file) {
			w.t.Errorf("%s did not reach the branch", step)
		}
	}
}

// startPair begins the two offered starts together so their scripts, which
// wait for each other, prove that the steps really overlap.
func (w *includedWalk) startPair(status obj) bool {
	w.t.Helper()
	if len(w.pair) == 0 {
		return false
	}
	first, second := w.pair[0], w.pair[1]
	if w.state(first) != "pending" || w.state(second) != "pending" ||
		!offers(status, first) || !offers(status, second) {
		return false
	}
	w.trace = append(w.trace, "begin "+first+" and "+second+" together")
	w.started[first], w.started[second] = 1, 1
	w.p.begin(w.id, first)
	w.p.begin(w.id, second)
	if w.blockPair {
		w.blocked, w.blockPair = first, false
	}
	waitStepStatus(w.t, w.p, w.id, second, "awaiting_close")
	if w.blocked == "" {
		waitStepStatus(w.t, w.p, w.id, first, "awaiting_close")
	}
	return true
}

func walkIncludedChildren(t *testing.T, seed int) {
	random := rand.New(rand.NewPCG(uint64(seed), 71))
	author := seed%2 == 0
	p := newProject(t, includedWalkPolicy(author, `version: 1
steps:
  - {id: b, type: workflow, workflow: first, parallel: true}
  - {id: c, type: workflow, workflow: second, parallel: true}
  - {id: verify, type: command, depends_on: [b, c], run: 'test -f first && test -f app.txt && test ! -f broken-b && test ! -f broken-c'}
`))
	if author {
		p.env = append(p.env, "DISTINCT_CLAUDE_SESSIONS=1")
	}
	p.nested("first", `steps:
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: write.md}
  - {id: test, type: command, depends_on: [implement], run: 'test -f first && test ! -f broken-b'}
  - {id: review, type: agent, read_only: true, agents: [{harness: claude}], instructions: write.md, depends_on: [test]}
  - {id: fix, type: agent, agents: [{harness: claude}], instructions: write.md, depends_on: [review]}
`)
	p.nested("second", `steps:
  - {id: scan, type: agent, read_only: true, agents: [{harness: claude}], instructions: write.md}
  - {id: implement, type: agent, agents: [{harness: claude}], instructions: write.md}
  - {id: test, type: command, depends_on: [implement], run: 'test -f second && test ! -f broken-c'}
`)
	p.write(".haro/workflows/first/write.md", "FIRST INSTRUCTIONS")
	p.write(".haro/workflows/second/write.md", "SECOND INSTRUCTIONS")
	p.write(".haro/config.yaml", "version: 1\nmax_parallel: 4\n")
	p.write("shared.txt", sharedSolutionBase)
	sync := p.folder("sync")
	p.env = append(p.env, "SYNC="+sync)
	p.commit("included children")
	w := &includedWalk{
		t: t, p: p, sync: sync, random: random, author: author,
		feedback: map[string]string{}, written: map[string]string{}, checked: map[string]bool{}, joinedAt: map[string]bool{},
		started: map[string]int{}, leftOut: map[string]bool{},
		consolidatorOf: map[string]string{
			"b.implement": "b.consolidate", "b.fix": "b.consolidate", "c.implement": "c.consolidate",
		},
		fixOf: map[string]string{"b.test": "b.implement", "c.test": "c.implement"},
		rescript: map[string]string{
			"b.implement": "touch first; echo b-again > app.txt; rm -f broken-b",
			"b.fix":       "echo b-fixed-again > fixed.txt",
			"c.implement": "touch second; echo c-again > second.txt; rm -f broken-c",
		},
	}
	w.leaveOutAttempt = seed%4 == 3
	defer func() {
		if t.Failed() || os.Getenv("HARO_WALK_TRACE") != "" {
			t.Logf("seed %d operations:\n%s", seed, strings.Join(w.trace, "\n"))
		}
	}()
	// The two children start writing at the same time; the second may block so
	// the walk can reopen work of the first while it runs.
	brokenB, brokenC := random.IntN(2) == 0, random.IntN(2) == 0
	bWork := "touch first; echo b-one > app.txt"
	if brokenB {
		bWork += "; touch broken-b"
	}
	cWork := "touch second; echo c-one > second.txt"
	if brokenC {
		cWork += "; touch broken-c"
	}
	block := random.IntN(3) == 0
	p.agent("b.implement", w.mutual(bWork, "b-start", "c-start"))
	if block {
		p.agent("c.implement", w.mutual(w.block(cWork), "c-start", "b-start"))
		w.blocked = "c.implement"
	} else {
		p.agent("c.implement", w.mutual(cWork, "c-start", "b-start"))
	}
	p.agent("b.fix", "echo b-fixed > fixed.txt")
	p.agent("b.review", `mkdir -p "$HARO_ARTIFACTS"; echo REVIEW-B > "$HARO_ARTIFACTS/review.md"`)
	p.agent("c.scan", `mkdir -p "$HARO_ARTIFACTS"; echo SCAN-C > "$HARO_ARTIFACTS/scan.md"`)
	id, main, branch := p.start()
	w.id, w.main, w.branch = id, main, branch
	w.started["b.implement"], w.started["c.implement"] = 1, 1
	p.begin(id, "b.implement")
	p.begin(id, "c.implement")
	waitStepStatus(t, p, id, "b.implement", "awaiting_close")
	if !block {
		waitStepStatus(t, p, id, "c.implement", "awaiting_close")
	}
	blockSince := time.Now()

	for turn := range 90 {
		w.turn = turn
		status := w.p.ok("status", w.id)
		w.verify(status)
		if get(status, "status") == "completed" {
			w.finish(status, map[string]string{"b.implement": "first", "c.implement": "second"})
			return
		}
		if w.blocked != "" && w.state(w.blocked) == "running" &&
			(firstAction(status) == nil || time.Since(blockSince) > 3*time.Second || random.IntN(6) == 0) {
			w.release()
			blockSince = time.Now()
			status = w.p.ok("status", w.id)
			if get(status, "status") == "completed" {
				w.finish(status, map[string]string{"b.implement": "first", "c.implement": "second"})
				return
			}
		}
		if w.leaveOutAttempt && !w.leftOut["c"] && w.state("c.implement") == "awaiting_close" &&
			get(getStep(status, "c.implement"), "conflicts.0") != "" {
			w.run("skip", "c.consolidate", "--reason", "leave the later child out")
			w.leftOut["c"] = true
			status = w.p.ok("status", w.id)
			w.verify(status)
			continue
		}
		if turn < 12 && random.IntN(3) == 0 {
			w.operateChildren(status)
			status = w.p.ok("status", w.id)
			w.joinOrder(status)
			if get(status, "status") == "completed" {
				w.finish(status, map[string]string{"b.implement": "first", "c.implement": "second"})
				return
			}
		}
		if turn >= 12 {
			// A failed check whose repair nobody offers is fixed from outside,
			// as the item walk does.
			if args := firstAction(status); args != nil && args[2] == "run" &&
				w.fixOf[args[4]] != "" && w.state(args[4]) == "failed" {
				w.trace = append(w.trace, "outside commit repairs "+args[4])
				w.p.git("-C", w.main, "rm", "-q", "--ignore-unmatch", "broken-b", "broken-c")
				if staged := w.p.git("-C", w.main, "diff", "--cached", "--name-only"); staged != "" {
					w.p.git("-C", w.main, "commit", "-qm", "Repair the failed check")
				}
				status = w.p.ok("status", w.id)
				w.verify(status)
			}
		}
		if firstAction(status) == nil && w.blocked == "" {
			t.Fatalf("no actionable next: %s", dump(status))
		}
		if firstAction(status) != nil {
			w.take(status)
		}
	}
	t.Fatalf("execution did not finish; operations:\n%s", strings.Join(w.trace, "\n"))
}

// operateChildren picks one random operation: reopen finished work of either
// child, commit outside the parts, edit a conflict by hand, or skip the
// optional writer of the first child.
func (w *includedWalk) operateChildren(status obj) {
	w.t.Helper()
	is := func(step, state string) bool { return get(getStep(status, step), "status") == state }
	var choices []func()
	for _, step := range []string{"b.implement", "b.test", "b.fix", "b.consolidate", "c.implement", "c.test", "c.consolidate"} {
		if w.leftOut["c"] && strings.HasPrefix(step, "c.") {
			continue
		}
		if k := w.kFor(step); k != "" {
			view := getStep(status, k)
			if get(view, "consolidation.attempts_used") == get(view, "consolidation.attempts_allowed") {
				continue
			}
		}
		if is(step, "completed") || is(step, "failed") {
			choices = append(choices, func() {
				w.run("reopen", step, "--cascade", "--feedback", fmt.Sprintf("walk-feedback-%d", len(w.trace)))
			})
		}
	}
	for _, file := range []string{"app.txt", "second.txt", "fixed.txt", fmt.Sprintf("new-%d.txt", len(w.trace))} {
		choices = append(choices, func() { w.outside(file) })
	}
	for _, step := range []string{"b.implement", "c.implement"} {
		if is(step, "awaiting_close") && get(getStep(status, step), "conflicts.0") != "" {
			choices = append(choices, func() { w.handEdit(status, step, step == "b.implement" && w.random.IntN(2) == 0) })
		}
	}
	if is("b.fix", "pending") && get(getStep(status, "b.fix"), "attempts") == "0" &&
		is("b.implement", "completed") && get(getStep(status, "b.implement"), "conflicts.0") == "" {
		choices = append(choices, func() {
			w.run("skip", "b.fix", "--reason", "the optional writer is not needed")
			w.trace = append(w.trace, "b.fix left out")
		})
	}
	if len(choices) == 0 {
		return
	}
	choices[w.random.IntN(len(choices))]()
}

// failedCheckWriter names the writer to fix when next offers the generic
// reopen placeholder: the failed check of a child points at its writer.
func (w *includedWalk) failedCheckWriter(status obj) string {
	for check, writer := range w.fixOf {
		if get(getStep(status, check), "status") == "failed" {
			return writer
		}
	}
	w.t.Fatalf("no failed check to fix: %s", dump(status))
	return ""
}

func walkIncludedLists(t *testing.T, seed int) {
	random := rand.New(rand.NewPCG(uint64(seed), 97))
	author := seed%2 == 0
	p := newProject(t, includedWalkPolicy(author, `version: 1
steps:
  - {id: b, type: workflow, workflow: first, parallel: true}
  - {id: c, type: workflow, workflow: second, parallel: true}
  - {id: verify, type: command, depends_on: [b, c], run: 'test -f first-list && test -f second-list && test ! -f broken-b && test ! -f broken-c'}
`))
	if author {
		p.env = append(p.env, "DISTINCT_CLAUDE_SESSIONS=1")
	}
	p.nested("first", `steps:
  - {id: list, type: agent, agents: [{harness: claude}], instructions: write.md, produces: [items.json]}
  - id: task
    depends_on: [list]
    for_each: items.json
    steps:
      - {id: write, type: agent, agents: [{harness: claude}], instructions: write.md}
      - {id: test, type: command, depends_on: [write], run: 'test -f first-$HARO_ITEM && test ! -f broken-b'}
`)
	p.nested("second", `steps:
  - {id: list, type: agent, agents: [{harness: claude}], instructions: write.md, produces: [items.json]}
  - {id: plan, type: agent, agents: [{harness: claude}], instructions: write.md, read_only: true, produces: [prep.json]}
  - id: preparation
    depends_on: [plan]
    for_each: prep.json
    steps:
      - {id: prepare, type: command, run: 'touch prepared'}
  - id: task
    depends_on: [list]
    parallel: true
    for_each: items.json
    steps:
      - {id: write, type: agent, agents: [{harness: claude}], instructions: write.md}
      - {id: test, type: command, depends_on: [write], run: 'test -f second-$HARO_ITEM && test ! -f broken-c'}
  - {id: nested, type: workflow, workflow: inner, depends_on: [task]}
  - {id: early, type: workflow, workflow: inner, parallel: true, depends_on: [nested]}
  - {id: late, type: workflow, workflow: inner, parallel: true, depends_on: [nested]}
`)
	p.nested("inner", `steps:
  - {id: write_extra, type: agent, agents: [{harness: claude}], instructions: write.md}
`)
	for _, name := range []string{"first", "second", "inner"} {
		p.write(".haro/workflows/"+name+"/write.md", "Write the work.")
	}
	p.write(".haro/config.yaml", "version: 1\nmax_parallel: 4\n")
	p.write("shared.txt", sharedSolutionBase)
	sync := p.folder("sync")
	p.env = append(p.env, "SYNC="+sync)
	p.commit("included lists")
	list := `mkdir -p .haro/artifacts/CHILD; printf '%s' '` + items("t1", "t2") + `' > .haro/artifacts/CHILD/items.json; touch MARK`
	w := &includedWalk{
		t: t, p: p, sync: sync, random: random, author: author,
		feedback: map[string]string{}, written: map[string]string{}, checked: map[string]bool{}, joinedAt: map[string]bool{},
		started: map[string]int{}, leftOut: map[string]bool{},
		consolidatorOf: map[string]string{
			"b.list":               "b.consolidate",
			"b.write@t1":           "b.consolidate_task@t1",
			"b.write@t2":           "b.consolidate_task@t2",
			"c.list":               "c.consolidate",
			"c.write@t1":           "c.consolidate@t1",
			"c.write@t2":           "c.consolidate@t2",
			"c.nested.write_extra": "c.consolidate",
			"c.early.write_extra":  "c.early.consolidate",
			"c.late.write_extra":   "c.late.consolidate",
		},
		fixOf: map[string]string{
			"b.test@t1": "b.write@t1", "b.test@t2": "b.write@t2",
			"c.test@t1": "c.write@t1", "c.test@t2": "c.write@t2",
		},
		pair: []string{"c.write@t1", "c.write@t2"},
		rescript: map[string]string{
			"b.list":               strings.NewReplacer("CHILD", "b", "MARK", "first-list-again").Replace(list) + "; rm -f broken-b",
			"b.write@t1":           "touch first-t1; echo b-t1-again > app.txt; rm -f broken-b",
			"b.write@t2":           "touch first-t2; echo b-t2-again > app.txt; rm -f broken-b",
			"c.list":               strings.NewReplacer("CHILD", "c", "MARK", "second-list-again").Replace(list) + "; rm -f broken-c",
			"c.write@t1":           "touch second-t1; echo c-t1-again > app.txt; rm -f broken-c",
			"c.write@t2":           "touch second-t2; echo c-t2-again > app.txt; rm -f broken-c",
			"c.nested.write_extra": "touch second-nested; echo c-nested-again > app.txt; rm -f broken-c",
			"c.early.write_extra":  "touch second-early; echo c-early-again > app.txt; rm -f broken-c",
			"c.late.write_extra":   "touch second-late; echo c-late-again > app.txt; rm -f broken-c",
		},
	}
	p.agent("b.list", w.mutual(strings.NewReplacer("CHILD", "b", "MARK", "first-list").Replace(list), "b-list", "c-list"))
	p.agent("c.list", w.mutual(strings.NewReplacer("CHILD", "c", "MARK", "second-list").Replace(list), "c-list", "b-list"))
	p.agent("c.plan", `printf '%s' '`+items("t1")+`' > .haro/artifacts/c/prep.json`)
	brokenB, brokenC := random.IntN(2) == 0, random.IntN(2) == 0
	b1 := "touch first-t1; echo b-t1 > app.txt"
	if brokenB {
		b1 += "; touch broken-b"
	}
	p.agent("b.write@t1", b1)
	p.agent("b.write@t2", "touch first-t2; echo b-t2 > app.txt")
	c1 := "touch second-t1; echo c-t1 > app.txt"
	if brokenC {
		c1 += "; touch broken-c"
	}
	block := random.IntN(3) == 0
	if block {
		c1 = w.block(c1)
		w.blockPair = true
	}
	p.agent("c.write@t1", w.mutual(c1, "c-item1", "c-item2"))
	p.agent("c.write@t2", w.mutual("touch second-t2; echo c-t2 > app.txt", "c-item2", "c-item1"))
	p.agent("c.nested.write_extra", "touch second-nested; echo c-nested > app.txt")
	p.agent("c.early.write_extra", "touch second-early; echo c-early > app.txt")
	p.agent("c.late.write_extra", "touch second-late; echo c-late > app.txt")
	w.leaveOutAttempt = seed%4 == 3
	defer func() {
		if t.Failed() {
			t.Logf("seed %d operations:\n%s", seed, strings.Join(w.trace, "\n"))
		}
	}()
	id, main, branch := p.start()
	w.id, w.main, w.branch = id, main, branch
	w.started["b.list"], w.started["c.list"] = 1, 1
	p.begin(id, "b.list")
	p.begin(id, "c.list")
	waitStepStatus(t, p, id, "b.list", "awaiting_close")
	waitStepStatus(t, p, id, "c.list", "awaiting_close")
	p.closed(id, "c.plan")
	blockSince := time.Now()

	for turn := range 130 {
		w.turn = turn
		status := w.p.ok("status", w.id)
		w.verify(status)
		if get(status, "status") == "completed" {
			w.finish(status, listWalkWork)
			return
		}
		if w.blocked != "" && w.state(w.blocked) == "running" &&
			(firstAction(status) == nil || time.Since(blockSince) > 3*time.Second || random.IntN(6) == 0) {
			w.release()
			blockSince = time.Now()
			status = w.p.ok("status", w.id)
			if get(status, "status") == "completed" {
				w.finish(status, listWalkWork)
				return
			}
		}
		if w.leaveOutAttempt && !w.leftOut["b.write@t2"] && w.state("b.write@t2") == "pending" &&
			w.state("b.write@t1") == "completed" {
			w.run("skip", "b.write@t2", "--reason", "leave the second item out")
			w.leftOut["b.write@t2"] = true
			status = w.p.ok("status", w.id)
			w.verify(status)
			continue
		}
		if turn < 16 && random.IntN(3) == 0 {
			w.operateLists(status)
			status = w.p.ok("status", w.id)
			w.joinOrder(status)
			if get(status, "status") == "completed" {
				w.finish(status, listWalkWork)
				return
			}
		}
		if turn >= 16 {
			// A failed check whose repair nobody offers is fixed from outside,
			// as the item walk does.
			if args := firstAction(status); args != nil && args[2] == "run" &&
				w.fixOf[args[4]] != "" && w.state(args[4]) == "failed" {
				w.trace = append(w.trace, "outside commit repairs "+args[4])
				w.p.git("-C", w.main, "rm", "-q", "--ignore-unmatch", "broken-b", "broken-c")
				if staged := w.p.git("-C", w.main, "diff", "--cached", "--name-only"); staged != "" {
					w.p.git("-C", w.main, "commit", "-qm", "Repair the failed check")
				}
				status = w.p.ok("status", w.id)
				w.verify(status)
			}
		}
		if w.startPair(status) {
			continue
		}
		if firstAction(status) == nil && w.blocked == "" {
			t.Fatalf("no actionable next: %s", dump(status))
		}
		if firstAction(status) != nil {
			w.take(status)
		}
	}
	t.Fatalf("execution did not finish; operations:\n%s", strings.Join(w.trace, "\n"))
}

var listWalkWork = map[string]string{
	"b.list": "first-list", "b.write@t1": "first-t1", "b.write@t2": "first-t2",
	"c.list": "second-list", "c.write@t1": "second-t1", "c.write@t2": "second-t2",
	"c.nested.write_extra": "second-nested", "c.early.write_extra": "second-early", "c.late.write_extra": "second-late",
}

// operateLists picks one random operation for the walk with lists: reopen
// finished work of either child, commit outside the parts, edit a conflicted
// item by hand, or skip the optional nested writer.
func (w *includedWalk) operateLists(status obj) {
	w.t.Helper()
	is := func(step, state string) bool { return get(getStep(status, step), "status") == state }
	steps := []string{"b.list", "b.write@t1", "b.test@t1", "b.write@t2", "c.list",
		"c.write@t1", "c.test@t1", "c.write@t2", "c.nested.write_extra", "c.early.write_extra", "c.late.write_extra"}
	var choices []func()
	for _, step := range steps {
		if w.leftOut[step] {
			continue
		}
		if k, ok := w.consolidatorOf[step]; ok {
			view := getStep(status, k)
			if get(view, "consolidation.attempts_used") == get(view, "consolidation.attempts_allowed") {
				continue
			}
		}
		if is(step, "completed") || is(step, "failed") {
			choices = append(choices, func() {
				w.run("reopen", step, "--cascade", "--feedback", fmt.Sprintf("walk-feedback-%d", len(w.trace)))
			})
		}
	}
	for _, file := range []string{"app.txt", "first-list", "second-list", fmt.Sprintf("new-%d.txt", len(w.trace))} {
		choices = append(choices, func() { w.outside(file) })
	}
	for _, step := range []string{"b.write@t1", "b.write@t2", "c.write@t1", "c.write@t2", "c.nested.write_extra", "c.early.write_extra", "c.late.write_extra"} {
		if is(step, "awaiting_close") && get(getStep(status, step), "conflicts.0") != "" {
			choices = append(choices, func() { w.handEdit(status, step, w.random.IntN(2) == 0) })
		}
	}
	if is("c.nested.write_extra", "pending") && is("c.list", "completed") &&
		get(getStep(status, "c.list"), "conflicts.0") == "" {
		choices = append(choices, func() {
			w.run("skip", "c.nested.write_extra", "--reason", "the nested writer is not needed")
			w.leftOut["c.nested.write_extra"] = true
			w.trace = append(w.trace, "c.nested.write_extra left out")
		})
	}
	if len(choices) == 0 {
		return
	}
	choices[w.random.IntN(len(choices))]()
}
