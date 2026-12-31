//go:build !windows

package e2e

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
)

const itemsFlow = `version: 1
description: Repeat for each task
steps:
  - {id: specify, type: agent, agents: [{harness: claude}], instructions: steps/design.md, produces: [spec.md, tasks.json]}
  - id: task
    depends_on: [specify]
    for_each: tasks.json
    steps:
      - {id: implement, type: agent, agents: [{harness: claude}], instructions: steps/implement.md, requires: [spec.md], produces: [notes.md]}
      - {id: test, type: command, depends_on: [implement], requires: [notes.md], run: "echo testing $HARO_ITEM; cat .haro/artifacts/task/$HARO_ITEM/notes.md; test ! -f broken"}
  - {id: verify, type: agent, depends_on: [task], agents: [{harness: claude}], instructions: steps/verify.md, requires: [spec.md]}
`

// items writes a list. Each item is an id, or an id and a title: "t1=Title".
// "t1=" has only the id, without the other fields.
func items(list ...string) string {
	var all []string
	for _, it := range list {
		id, title, ok := strings.Cut(it, "=")
		if ok && title == "" {
			all = append(all, fmt.Sprintf(`{"id":%q}`, id))
			continue
		}
		if !ok {
			title = "Title " + id
		}
		all = append(all, fmt.Sprintf(`{"id":%q,"title":%q,"details":"DETAILS-%s"}`, id, title, id))
	}
	return `{"items":[` + strings.Join(all, ",") + `]}`
}

func newItems(t *testing.T, list ...string) *proj {
	p := newProject(t, itemsFlow)
	p.list(items(list...))
	for _, id := range []string{"t0", "t1", "t2", "t3"} {
		p.agent("implement@"+id, `mkdir -p .haro/artifacts/task/`+id+`; echo NOTES-`+id+` > .haro/artifacts/task/`+id+`/notes.md; echo x >> `+id+`.txt`)
	}
	return p
}

// list sets the list that the agent of specify writes.
func (p *proj) list(text string) {
	p.t.Helper()
	p.agent("specify", `echo SPEC-CONTENT > .haro/artifacts/spec.md; printf '%s' '`+text+`' > .haro/artifacts/tasks.json`)
}

// closed runs an agent step and completes it.
func (p *proj) closed(id, step string, args ...string) obj {
	p.t.Helper()
	p.step("awaiting_close", id, step)
	return p.ok(append([]string{"step", "complete", id, step}, args...)...)
}

// item does all the work of an item.
func (p *proj) item(id, item string) {
	p.t.Helper()
	p.closed(id, "implement@"+item)
	p.step("completed", id, "test@"+item)
}

func TestNestedOrderRepeatOpenItem(t *testing.T) {
	t.Parallel()
	p := newItems(t, "t1", "t2")
	id, _, _ := p.start()
	p.closed(id, "specify")
	p.item(id, "t1")
	p.step("awaiting_close", id, "implement@t2")
	p.ok("step", "reopen", id, "implement@t1", "--feedback", "fix first", "--cascade")
	p.step("awaiting_close", id, "implement@t2", "--feedback", "finish second")
	p.ok("step", "complete", id, "implement@t2")
	contains(t, "earlier item can run again", get(p.ok("status", id), "ready"), "implement@t1")
}

// states lists the status of every step, in order.
func (p *proj) states(id string) string {
	p.t.Helper()
	var list []string
	for _, s := range p.ok("status", id)["steps"].([]any) {
		text := get(s, "id") + ":" + get(s, "status")
		if reason := get(s, "reason"); reason != "" {
			text += "(" + reason + ")"
		}
		list = append(list, text)
	}
	return strings.Join(list, " ")
}

func TestStepsAreRepeatedForEachItem(t *testing.T) {
	t.Parallel()
	p := newItems(t, "t1", "t2")
	d := p.ok("workflows", "describe", "flow")
	want(t, "described", get(d, "steps.1.type")+" "+get(d, "steps.1.for_each")+" "+get(d, "steps.1.steps.0.id"), "group tasks.json implement")
	lacks(t, "description", dump(d), "INSTRUCTIONS-")

	id, wt, branch := p.start("--task", "Do several things")
	want(t, "before the list", p.states(id), "specify:pending task:pending verify:pending")
	want(t, "ready", get(p.ok("status", id), "ready"), "[specify]")
	p.fails("invalid_state", "step", "run", id, "task")

	p.step("awaiting_close", id, "specify")
	contains(t, "format of the list", p.prompt("specify"), wt+"/.haro/artifacts/tasks.json", `{"items": [{"id": `)
	lacks(t, "there is no earlier list", p.prompt("specify"), "last closed list")
	want(t, "nothing is created until it is closed", p.states(id), "specify:awaiting_close task:pending verify:pending")
	c := p.ok("step", "complete", id, "specify")
	want(t, "items", get(c, "items"), "map[added:[t1 t2]]")
	want(t, "next", get(c, "execution.next"), "[haro step run "+id+" implement@t1]")
	want(t, "steps", p.states(id), "specify:completed task:pending implement@t1:pending test@t1:pending implement@t2:pending test@t2:pending verify:pending")
	v := p.ok("status", id)
	want(t, "group", get(v, "steps.1"), "map[attempts:0 depends_on:[specify] id:task items:[map[id:t1 status:pending title:Title t1] map[id:t2 status:pending title:Title t2]] status:pending type:group]")
	want(t, "its steps say which item", get(v, "steps.2.item")+get(v, "steps.3.item")+get(v, "steps.4.item")+get(v, "steps.6.item"), "t1t1t2")

	for _, step := range []string{"implement@t2", "test@t1", "test@t2", "verify"} {
		p.fails("dependencies_pending", "step", "run", id, step)
	}
	for _, args := range [][]string{{"run"}, {"complete"}, {"cancel"}, {"reopen", "--feedback", "x"}, {"skip", "--reason", "x"}} {
		contains(t, args[0]+" on the group", get(p.fails("invalid_state", append([]string{"step", args[0], id, "task"}, args[1:]...)...), "error.message"), "implement@t1")
	}

	p.step("awaiting_close", id, "implement@t1")
	want(t, "while it is open", get(p.ok("status", id), "steps.1.status")+" "+get(p.ok("status", id), "steps.1.items.0.status"), "awaiting_close awaiting_close")
	contains(t, "prompt", p.prompt("implement@t1"), "Do several things", "INSTRUCTIONS-implement", "SPEC-CONTENT", "# Item: t1 - Title t1 (1 of 2)", "DETAILS-t1",
		"t2 - Title t2", wt+"/.haro/artifacts/task/t1/notes.md")
	lacks(t, "prompt", p.prompt("implement@t1"), "DETAILS-t2")
	c = p.ok("step", "complete", id, "implement@t1", "--message", "feat: the first")
	want(t, "artifact", get(c, "artifacts.0.name"), "task/t1/notes.md")
	want(t, "no list was closed", get(c, "items"), "")
	tested := p.step("completed", id, "test@t1")
	want(t, "the command knows its item and has its files", get(tested, "attempts.0.output"), "testing t1\nNOTES-t1")
	want(t, "next item", get(tested, "execution.next"), "[haro step run "+id+" implement@t2]")
	v = p.ok("status", id)
	want(t, "progress", get(v, "steps.1.status")+" "+get(v, "steps.1.items.0.status")+" "+get(v, "steps.1.items.1.status"), "pending completed pending")
	want(t, "the report has the result", get(v, "steps.2.result")+get(p.ok("report", id), "steps.2.history.0.result.outcome"), "pass")

	p.item(id, "t2")
	contains(t, "second prompt", p.prompt("implement@t2"), "(2 of 2)", "DETAILS-t2", "t1 - Title t1 (completed)", "changes.diff")
	lacks(t, "second prompt", p.prompt("implement@t2"), "NOTES-t1")
	want(t, "group", p.status(id, "task"), "completed")

	want(t, "end", get(p.closed(id, "verify"), "execution.status"), "completed")
	if isThere(wt) {
		t.Fatal("the worktree must be removed")
	}
	want(t, "a commit for each", p.git("log", "--format=%s", "--name-only", "main.."+branch), "haro(flow): implement@t2\n\nt2.txt\nfeat: the first\n\nt1.txt")
	contains(t, "trailer", p.git("log", "-1", "--format=%B", branch), "Haro-Step: implement@t2")

	u := p.ok("usage", id)
	want(t, "items", get(u, "items.0.group")+" "+get(u, "items.0.id")+" "+get(u, "items.0.attempts")+" "+get(u, "items.0.cost_usd")+" "+get(u, "items.1.id")+get(u, "items.2"), "task t1 2 0.5 t2")
	want(t, "steps", get(u, "steps.1.id")+" "+get(u, "steps.5.id")+get(u, "steps.6"), "implement@t1 verify")
	want(t, "nothing is counted twice", get(u, "total.attempts")+" "+get(u, "total.cost_usd"), "6 2")
}

func TestAnItemThatFailsIsCorrectedBeforeTheNext(t *testing.T) {
	t.Parallel()
	p := newItems(t, "t1", "t2")
	id, _, branch := p.start()
	p.closed(id, "specify")
	good := p.read(p.fake + "/implement@t1.sh")
	p.agent("implement@t1", good+`; touch broken`)
	p.closed(id, "implement@t1")
	v := p.step("failed", id, "test@t1")
	want(t, "group", get(v, "execution.steps.1.status")+" "+get(v, "execution.status"), "failed failed")
	p.fails("dependencies_pending", "step", "run", id, "implement@t2")

	p.fails("cascade_required", "step", "reopen", id, "implement@t1", "--feedback", "IT-BREAKS")
	want(t, "reset", get(p.ok("step", "reopen", id, "implement@t1", "--feedback", "IT-BREAKS", "--cascade"), "reset"), "[test@t1]")
	p.agent("implement@t1", good+`; rm broken`)
	p.item(id, "t1")
	contains(t, "prompt", p.prompt("implement@t1"), "IT-BREAKS", "Previous attempt", "NOTES-t1")
	p.item(id, "t2")
	lacks(t, "feedback of another item", p.prompt("implement@t2"), "IT-BREAKS")

	p.step("awaiting_close", id, "verify")
	contains(t, "verify", p.prompt("verify"), "Feedback given to implement@t1", "IT-BREAKS")
	r := p.ok("step", "reopen", id, "implement@t1", "--feedback", "LATER", "--cascade")
	want(t, "the other items stay", get(r, "reset"), "[test@t1 verify]")
	want(t, "states", p.states(id), "specify:completed task:pending implement@t1:pending test@t1:pending implement@t2:completed test@t2:completed verify:pending")
	p.agent("implement@t1", good)
	p.item(id, "t1")
	want(t, "end", get(p.closed(id, "verify"), "execution.status"), "completed")
	want(t, "corrected on top", p.git("show", branch+":t2.txt")+p.git("show", branch+":t1.txt"), "xx\nx\nx")
}

func TestItemsAreSkippedCancelledAndInterruptedOnTheirOwn(t *testing.T) {
	t.Parallel()
	p := newItems(t, "t1", "t2", "t3")
	p.showUsage()
	id, wt, _ := p.start()
	p.closed(id, "specify")
	p.ok("step", "skip", id, "implement@t1", "--reason", "not needed")
	p.fails("dependencies_pending", "step", "run", id, "implement@t2")
	p.ok("step", "skip", id, "test@t1", "--reason", "not needed")
	want(t, "item", get(p.ok("status", id), "steps.1.items.0.status"), "skipped")

	good := p.read(p.fake + "/implement@t2.sh")
	p.agent("implement@t2", `echo half > half.txt; sleep 60`)
	p.ok("step", "run", id, "implement@t2", "--detach")
	waitFor(t, "partial work", func() bool { return isThere(wt + "/half.txt") })
	want(t, "group", get(p.ok("status", id), "steps.1.status")+" "+get(p.ok("status", id), "steps.1.items.1.status"), "running running")
	want(t, "step cancelled", get(p.ok("step", "cancel", id, "implement@t2"), "usage.step.id"), "implement@t2")
	p.ok("step", "run", id, "implement@t2", "--detach")
	want(t, "execution cancelled", get(p.ok("cancel", id), "usage.steps.0.id"), "implement@t2")
	want(t, "resumed", get(p.ok("resume", id), "next"), "[haro step run "+id+" implement@t2]")

	p.agent("implement@t2", good+`; rm half.txt`)
	p.item(id, "t2")
	p.agent("implement@t3", `echo half > half.txt; sleep 60`)
	cmd := p.cmd("step", "run", id, "implement@t3")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "partial work", func() bool { return isThere(wt + "/half.txt") })
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	want(t, "only the running one", p.states(id), "specify:completed task:failed implement@t1:skipped(not needed) test@t1:skipped(not needed) "+
		"implement@t2:completed test@t2:completed implement@t3:failed(interrupted) test@t3:pending verify:pending")
	p.agent("implement@t3", `rm half.txt; mkdir -p .haro/artifacts/task/t3; echo N > .haro/artifacts/task/t3/notes.md`)
	p.item(id, "t3")
	want(t, "end", get(p.closed(id, "verify"), "execution.status"), "completed")
}

func TestInvalidListsAreRejected(t *testing.T) {
	t.Parallel()
	p := newItems(t)
	id, _, _ := p.start()
	many := make([]string, 51)
	for i := range many {
		many[i] = fmt.Sprint("t", i)
	}
	for text, message := range map[string]string{
		`not json`:                            "invalid character",
		` `:                                   "missing or empty",
		`{"items":[]}`:                        "from 1 to 50 items, found 0",
		items(many...):                        "found 51",
		items("t1", "t1"):                     `"t1" is repeated`,
		items("a/b"):                          `"a/b"`,
		items(strings.Repeat("a", 41)):        "40",
		items("T1"):                           `"T1"`,
		`{"items":[{"id":"t1","title":"x"}]}`: "details",
		`{"items":[{"id":"t1","title":" ","details":"x"}]}`:            "title",
		`{"items":[{"id":"t1","title":"x","details":"x","after":[]}]}`: "after",
		items("t1") + ` more`: "after the list",
		items("t0", "t1="):    `items[1]: "t1" has only its id, and it is not in the last closed list: write also its title and details`,
	} {
		p.list(text)
		v := p.step("failed", id, "specify")
		want(t, "reason for "+text, get(v, "reason"), "invalid_items")
		contains(t, "message for "+text, get(v, "attempts.0.message"), "tasks.json", message)
		p.fails("invalid_state", "step", "complete", id, "specify")
	}
	p.agent("specify", `echo S > .haro/artifacts/spec.md`)
	want(t, "no list", get(p.step("failed", id, "specify"), "reason"), "invalid_items")
	want(t, "nothing created", p.states(id), "specify:failed(invalid_items) task:pending verify:pending")

	p.list(items("t1"))
	p.step("awaiting_close", id, "specify")
	contains(t, "the agent is told", p.prompt("specify"), "missing or empty")
	wt := get(p.ok("status", id), "worktree")
	p.write(wt+"/.haro/artifacts/tasks.json", "edited")
	p.fails("invalid_items", "step", "complete", id, "specify")
	want(t, "still open", p.states(id), "specify:awaiting_close task:pending verify:pending")
	p.write(wt+"/.haro/artifacts/tasks.json", items("t2"))
	want(t, "what was closed", get(p.ok("step", "complete", id, "specify"), "items"), "map[added:[t2]]")
}

func TestAListThatChanges(t *testing.T) {
	t.Parallel()
	p := newItems(t, "t1", "t2", "t3", "s1", "s2")
	id, _, branch := p.start()
	p.closed(id, "specify")
	p.item(id, "t1")
	p.item(id, "t2")
	p.closed(id, "implement@t3")
	for _, step := range []string{"implement@s1", "test@s1", "implement@s2"} {
		p.ok("step", "skip", id, step, "--reason", "no")
	}

	r := p.ok("step", "reopen", id, "specify", "--feedback", "MORE", "--cascade")
	want(t, "reset", get(r, "reset"), "[implement@t1 test@t1 implement@t2 test@t2 implement@t3]")
	p.fails("dependencies_pending", "step", "run", id, "implement@t1")
	p.fails("dependencies_pending", "step", "run", id, "test@s2") // although its implement was skipped
	p.list(items("t0", "t3", "t1", "s1", "s2=Other"))
	p.step("awaiting_close", id, "specify")
	contains(t, "the agent sees its list", p.prompt("specify"), "Previous version of tasks.json", "DETAILS-t2")
	c := p.ok("step", "complete", id, "specify")
	want(t, "changes", get(c, "items"), "map[added:[t0] changed:[s2] kept:[t3 t1] removed:[t2]]")
	const after = "specify:completed task:pending implement@t0:pending test@t0:pending implement@t3:completed test@t3:pending " +
		"implement@t1:completed test@t1:completed implement@s1:skipped(no) test@s1:skipped(no) implement@s2:pending test@s2:pending "
	want(t, "steps in the new order", p.states(id), after+"implement@t2:skipped(removed_from_list) test@t2:skipped(removed_from_list) verify:pending")
	want(t, "current items", get(p.ok("status", id), "steps.1.items.4.id")+get(p.ok("status", id), "steps.1.items.5"), "s2")
	want(t, "the work of a removed item stays", p.git("show", branch+":t2.txt"), "x")
	contains(t, "events", dump(p.ok("report", id)["events"]), `"items_updated"`)
	want(t, "its use counts", get(p.ok("usage", id), "items.5.id")+" "+get(p.ok("usage", id), "items.5.attempts"), "t2 2")

	p.item(id, "t0")
	want(t, "what was left of t3", get(p.step("completed", id, "test@t3"), "execution.next"), "[haro step run "+id+" implement@s2]")

	// The text of an item changes after it was closed, and a removed one returns.
	p.ok("step", "reopen", id, "specify", "--feedback", "AGAIN", "--cascade")
	p.list(items("t0=New title", "t1", "t2"))
	want(t, "changes", get(p.closed(id, "specify"), "items"), "map[added:[t2] changed:[t0] kept:[t1] removed:[t3 s1 s2]]")
	p.step("awaiting_close", id, "implement@t0")
	contains(t, "prompt", p.prompt("implement@t0"), "New title", "Previous attempt", "(1 of 3)")
	lacks(t, "removed items", p.prompt("implement@t0"), "Title t3")
	p.ok("step", "complete", id, "implement@t0")
	p.step("completed", id, "test@t0")
	want(t, "the returned item is done again", p.status(id, "implement@t1")+" "+p.status(id, "implement@t2"), "completed pending")

	// One that was kept is reopened as usual.
	want(t, "reopened", get(p.ok("step", "reopen", id, "implement@t1", "--feedback", "AFFECTED", "--cascade"), "reset"), "[test@t1]")
	p.item(id, "t1")
	p.item(id, "t2")
	want(t, "end", get(p.closed(id, "verify"), "execution.status"), "completed")
}

func TestAnItemWithOnlyItsIDStaysAsItWas(t *testing.T) {
	t.Parallel()
	p := newItems(t)
	p.write(".haro/workflows/flow/workflow.yaml", strings.Replace(itemsFlow, "steps/verify.md, requires: [spec.md]", "steps/verify.md, requires: [spec.md, tasks.json]", 1))
	p.list(strings.Replace(items("t1", "t2", "t3"), "DETAILS-t1", `a && b <c> \"d\"\nDETAILS-t1`, 1))
	id, wt, _ := p.start()
	p.closed(id, "specify")
	p.item(id, "t1")
	p.closed(id, "implement@t2")

	p.ok("step", "reopen", id, "specify", "--feedback", "MORE", "--cascade")
	p.list(items("t0", "t1=", "t3="))
	p.agent("specify", p.read(p.fake+"/specify.sh")+"; touch extra.txt")
	p.step("awaiting_close", id, "specify")
	contains(t, "the agent is told", p.prompt("specify"), "The last closed list has these items: t1, t2, t3.", `{"id": "t1"}`, "Previous version of tasks.json\n\nWrite the file again, with all its items")

	// Closing is cut short after the list was completed, and repeated.
	hook := p.dir + "/.git/hooks/pre-commit"
	p.write(hook, "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	p.fails("commit_failed", "step", "complete", id, "specify")
	want(t, "nothing changed yet", p.status(id, "implement@t1")+" "+p.status(id, "implement@t2"), "pending pending")
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	c := p.ok("step", "complete", id, "specify")
	want(t, "changes", get(c, "items"), "map[added:[t0] kept:[t1] removed:[t2]]")
	want(t, "steps", p.states(id), "specify:completed task:pending implement@t0:pending test@t0:pending implement@t1:completed test@t1:completed "+
		"implement@t3:pending test@t3:pending implement@t2:skipped(removed_from_list) test@t2:skipped(removed_from_list) verify:pending")
	saved := p.read(p.run(id) + "/artifacts/specify/2/tasks.json")
	contains(t, "saved list", saved, "Title t1", `a && b <c> \"d\"\nDETAILS-t1`, "DETAILS-t0", "DETAILS-t3")
	want(t, "list in the worktree", p.read(wt+"/.haro/artifacts/tasks.json"), saved)

	// The list that counts is the last closed one, without the removed items.
	p.ok("step", "reopen", id, "specify", "--feedback", "AGAIN", "--cascade")
	for text, message := range map[string]string{
		items("t1=", "t2="):                               `items[1]: "t2" has only its id`,
		items("t1=", "t1="):                               `"t1" is repeated`,
		`{"items":[{"id":"t1","title":"x"}]}`:             "details is required",
		`{"items":[{"id":"t1","details":"x"}]}`:           "title is required",
		`{"items":[{"id":"t1","title":"","details":""}]}`: "title is required",
	} {
		p.list(text)
		v := p.step("failed", id, "specify")
		contains(t, "message for "+text, get(v, "reason")+" "+get(v, "attempts.0.message"), "invalid_items", message)
	}
	contains(t, "without the removed one", p.prompt("specify"), "these items: t0, t1, t3.")
	p.list(items("t1=", "t0=", "t3=Other"))
	want(t, "changes", get(p.closed(id, "specify"), "items"), "map[changed:[t3] kept:[t1]]")
	p.item(id, "t0")
	contains(t, "the item is complete for the others", p.prompt("implement@t0"), "DETAILS-t0", "t1 - Title t1 (completed)")
	p.item(id, "t3")
	want(t, "end", get(p.closed(id, "verify"), "execution.status"), "completed")
	contains(t, "what later steps read", p.prompt("verify"), "DETAILS-t1", "DETAILS-t0", "Other")
}

// Only what the change of the list reset is closed again.
func TestWorkResetForAnotherReasonIsNotKept(t *testing.T) {
	t.Parallel()
	p := newItems(t, "t1", "t2")
	p.write(".haro/workflows/flow/workflow.yaml", strings.Replace(strings.Replace(itemsFlow, "steps:\n", "steps:\n  - {id: base, type: command, run: \"true\"}\n", 1),
		"depends_on: [specify]", "depends_on: [specify, base]", 1))
	id, _, _ := p.start()
	p.step("completed", id, "base")
	p.closed(id, "specify")
	p.item(id, "t1")
	p.item(id, "t2")
	p.ok("step", "reopen", id, "implement@t1", "--feedback", "x", "--cascade")
	p.ok("step", "reopen", id, "specify", "--feedback", "x", "--cascade")
	want(t, "kept", get(p.closed(id, "specify"), "items"), "map[kept:[t2]]")
	want(t, "t1", p.status(id, "implement@t1")+p.status(id, "test@t1"), "pendingpending")
	p.item(id, "t1")

	p.ok("step", "reopen", id, "specify", "--feedback", "x", "--cascade")
	p.ok("step", "reopen", id, "base", "--feedback", "x", "--cascade")
	p.step("completed", id, "base")
	want(t, "nothing kept", get(p.closed(id, "specify"), "items"), "")
	want(t, "all again", p.status(id, "implement@t1")+p.status(id, "test@t2"), "pendingpending")
}

func TestAListMadeAgainBecauseOfAnEarlierStep(t *testing.T) {
	t.Parallel()
	p := newItems(t, "t1", "t2")
	p.write(".haro/workflows/flow/workflow.yaml", strings.Replace(itemsFlow, "steps:\n  - {id: specify,",
		"steps:\n  - {id: explore, type: command, run: \"true\"}\n  - {id: specify, depends_on: [explore],", 1))
	id, _, _ := p.start()
	p.step("completed", id, "explore")
	p.closed(id, "specify")
	p.item(id, "t1")
	p.ok("step", "reopen", id, "explore", "--feedback", "x", "--cascade")
	p.step("completed", id, "explore")
	want(t, "until the list is closed", p.states(id), "explore:completed specify:pending task:pending implement@t1:pending(was_closed) test@t1:pending(was_closed) "+
		"implement@t2:pending test@t2:pending verify:pending")
	want(t, "kept", get(p.closed(id, "specify"), "items"), "map[kept:[t1]]")
	want(t, "next", get(p.ok("status", id), "ready"), "[implement@t2]")
}

func TestAListThatIsNotMade(t *testing.T) {
	t.Parallel()
	p := newItems(t, "t1", "t2")
	fails := func(id string) {
		t.Helper()
		p.agent("specify", `RESULT='`+reported+`'`)
		p.step("failed", id, "specify")
		p.ok("step", "skip", id, "specify", "--reason", "no list")
	}
	id, _, _ := p.start()
	fails(id)
	want(t, "next", get(p.ok("status", id), "ready")+" "+get(p.ok("status", id), "next"), "[] [haro step skip "+id+" task --reason <text>]")
	contains(t, "it cannot run", get(p.fails("invalid_state", "step", "run", id, "task"), "error.message"), "skip")
	p.ok("step", "skip", id, "task", "--reason", "no list")
	want(t, "goes on", get(p.ok("status", id), "ready"), "[verify]")

	id, _, _ = p.start()
	p.ok("step", "skip", id, "task", "--reason", "not now")
	p.list(items("t1"))
	want(t, "a list for nobody", get(p.closed(id, "specify"), "items"), "")
	want(t, "steps", p.states(id), "specify:completed task:skipped(not now) verify:pending")

	id, _, _ = p.start()
	p.list(items("t1", "t2"))
	p.closed(id, "specify")
	p.item(id, "t1")
	p.ok("step", "reopen", id, "specify", "--feedback", "x", "--cascade")
	fails(id)
	want(t, "the last closed list goes on", p.states(id), "specify:skipped(no list) task:pending implement@t1:completed test@t1:completed implement@t2:pending test@t2:pending verify:pending")
}

func TestAListMadeByACommand(t *testing.T) {
	t.Parallel()
	p := newProject(t, `version: 1
steps:
  - {id: list, type: command, run: 'mkdir -p .haro/artifacts; cat "$FAKE/list" > .haro/artifacts/tasks.json', produces: [tasks.json]}
  - {id: a, for_each: tasks.json, depends_on: [list], steps: [{id: one, type: command, run: "echo $HARO_ITEM >> one.txt"}]}
  - {id: b, for_each: tasks.json, depends_on: [a], steps: [{id: two, type: command, run: "echo $HARO_ITEM >> two.txt"}]}
`)
	id, _, branch := p.start()
	p.write(p.fake+"/list", "{}")
	contains(t, "invalid", get(p.step("failed", id, "list"), "reason"), "invalid_items", "tasks.json")
	p.write(p.fake+"/list", items("x"))
	want(t, "both groups", get(p.step("completed", id, "list"), "items"), "map[added:[x]]")
	p.step("completed", id, "one@x")
	p.write(p.fake+"/list", items("x", "y"))
	p.ok("step", "reopen", id, "list", "--feedback", "x", "--cascade")
	want(t, "same rule", get(p.step("completed", id, "list"), "items"), "map[added:[y] kept:[x]]")
	want(t, "steps", p.states(id), "list:completed a:pending one@x:completed one@y:pending b:pending two@x:pending two@y:pending")
	p.fails("dependencies_pending", "step", "run", id, "two@x")
	for _, step := range []string{"one@y", "two@x", "two@y"} {
		p.step("completed", id, step)
	}
	want(t, "end", get(p.ok("status", id), "status"), "completed")
	want(t, "work", p.git("show", branch+":one.txt")+" "+p.git("show", branch+":two.txt"), "x\ny x\ny")
	u := p.ok("usage", id)
	want(t, "by group", get(u, "items.1.group")+get(u, "items.1.id")+" "+get(u, "items.2.group")+get(u, "items.2.id"), "ay bx")

	p.ok("step", "reopen", id, "list", "--feedback", "x", "--cascade")
	p.write(p.fake+"/list", items("x=", "z="))
	contains(t, "unknown id", get(p.step("failed", id, "list"), "reason"), "invalid_items", `"z" has only its id`)
	p.write(p.fake+"/list", items("y=", "x="))
	want(t, "only the ids", get(p.step("completed", id, "list"), "items"), "map[kept:[y x]]")
	want(t, "end", get(p.ok("status", id), "status"), "completed")
	contains(t, "saved list", p.read(p.run(id)+"/artifacts/list/5/tasks.json"), "DETAILS-x", "DETAILS-y")
}

func TestInvalidGroups(t *testing.T) {
	t.Parallel()
	p := newProject(t, one)
	const list = "  - {id: list, type: command, run: x, produces: [l.json]}\n"
	inner := `{id: in, type: command, run: x}`
	group := func(rest string) string { return list + "  - {id: g, " + rest + "}\n" }
	good := "depends_on: [list], for_each: l.json, steps: [" + inner + "]"
	for name, c := range map[string]struct{ yaml, message string }{
		"no list":            {group("depends_on: [list], steps: [" + inner + "]"), "for_each"},
		"no steps":           {group("depends_on: [list], for_each: l.json"), "for_each"},
		"other fields":       {group(good + ", run: x"), "only id, depends_on, for_each, parallel, consolidate and steps"},
		"type":               {group(good + ", type: group"), "only id, depends_on, for_each, parallel, consolidate and steps"},
		"nested":             {group("depends_on: [list], for_each: l.json, steps: [{id: h, for_each: l.json, steps: [" + inner + "]}]"), "steps.h.for_each: a group cannot be inside another"},
		"unknown list":       {group("depends_on: [list], for_each: z.json, steps: [" + inner + "]"), `steps.g.for_each: no step produces "z.json"`},
		"not a dependency":   {group("for_each: l.json, steps: [" + inner + "]"), "not in depends_on"},
		"repeated id":        {group("depends_on: [list], for_each: l.json, steps: [{id: list, type: command, run: x}]"), "steps.list: duplicate id"},
		"invalid inner step": {group("depends_on: [list], for_each: l.json, steps: [{id: in, type: command}]"), "steps.in.run"},
		"inner on outer":     {group("depends_on: [list], for_each: l.json, steps: [{id: in, type: command, run: x, depends_on: [list]}]"), "steps.in.depends_on"},
		"outer on inner":     {group(good) + "  - {id: z, type: command, run: x, depends_on: [in]}\n", "depend on g"},
		"inner cycle":        {group("depends_on: [list], for_each: l.json, steps: [{id: in, type: command, run: x, depends_on: [in]}]"), "cycle: in -> in"},
		"outer cycle":        {"  - {id: list, type: command, run: x, produces: [l.json], depends_on: [g]}\n  - {id: g, " + good + "}\n", "cycle"},
		"one per item":       {group("depends_on: [list], for_each: l.json, steps: [{id: in, type: command, run: x, produces: [n.md]}]") + "  - {id: z, type: command, run: x, depends_on: [g], requires: [n.md]}\n", "once for each item"},
		"list per item":      {group("depends_on: [list], for_each: l.json, steps: [{id: in, type: command, run: x, produces: [n.md]}]") + "  - {id: h, depends_on: [g], for_each: n.md, steps: [{id: i2, type: command, run: x}]}\n", "once for each item"},
		"folder of a group":  {group(good) + "  - {id: z, type: command, run: x, produces: [g/n.md]}\n", "reserved for the items of g"},
		"inner instructions": {group("depends_on: [list], for_each: l.json, steps: [{id: in, type: agent, agents: [{harness: claude}], instructions: steps/none.md}]"), "steps.in.instructions"},
		"unknown requires":   {group("depends_on: [list], for_each: l.json, steps: [{id: in, type: command, run: x, requires: [z]}]"), `steps.in.requires: no step produces "z"`},
	} {
		p.write(".haro/workflows/flow/workflow.yaml", "version: 1\nsteps:\n"+c.yaml)
		contains(t, name, get(p.fails("invalid_workflow", "run", "flow"), "error.message"), c.message)
	}
	p.write(".haro/workflows/flow/workflow.yaml", "version: 1\nsteps:\n"+group(good))
	p.start()
}

func TestAccessAndScratchFolderOfAnItem(t *testing.T) {
	t.Parallel()
	p := newItems(t, "t1", "t2")
	ext := p.folder("ext")
	id, _, _ := p.start()
	p.closed(id, "specify")
	good := p.read(p.fake + "/implement@t1.sh")
	p.agent("implement@t1", `DENY_READ="`+ext+`/note.txt"`+needsAccess)
	v := p.step("awaiting_approval", id, "implement@t1")
	want(t, "shown", get(v, "execution.steps.1.status")+" "+get(v, "execution.status"), "awaiting_approval awaiting_approval")
	p.fails("invalid_state", "step", "allow", id, "task")
	p.ok("step", "allow", id, "implement@t1")
	s := p.scratch("implement@t1")
	if !strings.HasSuffix(s, "/implement@t1") || !isThere(s) {
		t.Fatalf("scratch folder at %s", s)
	}
	p.agent("implement@t1", good)
	p.item(id, "t1")
	if isThere(s) {
		t.Fatal("scratch folder left behind")
	}
	if _, err := os.Stat(p.run(id) + "/artifacts/implement@t1/2/task/t1/notes.md"); err != nil {
		t.Fatal(err)
	}
}
