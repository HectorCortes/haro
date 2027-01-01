//go:build !windows

package e2e

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorktreeIgnoreSpellings(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"tools", "tools/", "./tools"} {
		for _, mode := range []string{"serial", "list", "included"} {
			t.Run(mode+"/"+entry, func(t *testing.T) {
				t.Parallel()
				const child = `steps:
  - {id: write, type: agent, agents: [{harness: claude}], instructions: write.md}
`
				var p *proj
				step := "write"
				work := "mkdir -p tools; echo cache > tools/cache; echo joined > app.txt"
				if mode != "serial" {
					// The staged clone has no unique local commits that require
					// Haro to keep the part.
					work += "\ngit clone -q . tools/dep && git add tools/dep || exit 3"
				}
				switch mode {
				case "serial":
					p = newProject(t, "version: 1\n"+strings.Replace(child, "write.md", "steps/implement.md", 1))
					p.agent(step, work)
				case "list":
					p = parallelFixture(t, "true")
					step = "implement@t1"
					p.writer("t1", work)
				case "included":
					p = newProject(t, parallelIncludedFlow)
					p.nested("first", child)
					p.nested("second", child)
					p.write(".haro/workflows/first/write.md", "Write first")
					p.write(".haro/workflows/second/write.md", "Write second")
					step = "b.write"
					p.agent(step, work)
				}
				p.write(".haro/config.yaml", "version: 1\nworktree:\n  ignore: ["+entry+"]\n")
				p.commit("configure ignore")
				id, main, branch := p.start()
				if mode == "list" {
					p.closed(id, "specify")
				}
				p.step("awaiting_close", id, step)
				part := get(getStep(p.ok("status", id), step), "worktree")
				if mode != "serial" && !isThere(filepath.Join(part, "tools", "cache")) {
					t.Fatal("ignored files are missing from the part before close")
				}
				result := p.ok("step", "complete", id, step)
				want(t, "excluded path", get(result, "not_in_branch"), "[tools]")
				want(t, "joined changes", p.git("diff", "--name-only", "main", branch), "app.txt")
				if mode != "serial" {
					evidence := filepath.Join(p.run(id), "attempts", step, "1", "not_in_branch", "tools", "cache")
					want(t, "saved evidence", p.read(evidence), "cache\n")
					if isThere(part) || isThere(filepath.Join(main, "tools")) {
						t.Fatal("ignored tools kept in a parallel worktree")
					}
				}
			})
		}
	}
}

func TestJoinConflictIgnoreEntry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file, existing, entry string
		included                    bool
	}{
		{name: "visible directory", file: "tools/cache", entry: "tools/cache"},
		{name: "existing hidden directory", file: ".atl/skill-registry.md", existing: ".atl/project.md", entry: ".atl/skill-registry.md"},
		{name: "existing file", file: "app.txt"},
		{name: "included", file: ".atl/skill-registry.md", entry: ".atl", included: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var p *proj
			var id, first, second string
			write := func(value string) string {
				return fmt.Sprintf("mkdir -p %q; echo %s > %q", filepath.Dir(tc.file), value, tc.file)
			}
			if tc.included {
				p = newProject(t, parallelIncludedFlow)
				for _, name := range []string{"first", "second"} {
					p.nested(name, `steps:
  - {id: write, type: agent, agents: [{harness: claude}], instructions: write.md}
`)
					p.write(".haro/workflows/"+name+"/write.md", "Write")
				}
				p.commit("include workflows")
				first, second = "b.write", "c.write"
				p.agent(first, write("first"))
				p.agent(second, write("second"))
				id, _, _ = p.start()
			} else {
				p = parallelFixture(t, "true")
				if tc.existing != "" {
					p.write(tc.existing, "project file\n")
					p.commit("track project file")
				}
				first, second = "implement@t1", "implement@t2"
				p.writer("t1", write("first"))
				p.writer("t2", write("second"))
				id, _, _ = p.startParts()
			}
			p.step("awaiting_close", id, second)
			p.closed(id, first)
			if !tc.included {
				p.step("completed", id, "test@t1")
			}
			conflict := p.fails("join_conflict", "step", "complete", id, second)
			if tc.entry == "" {
				want(t, "ignore entries", get(conflict, "error.details.ignore_entries"), "")
				lacks(t, "message", get(conflict, "error.message"), "Both sides created", "worktree.ignore")
				return
			}
			want(t, "ignore entries", get(conflict, "error.details.ignore_entries"), "["+tc.entry+"]")
			contains(t, "hint", get(conflict, "error.message"), "Both sides created "+tc.file, "where "+second+" started", fmt.Sprintf("add %q to worktree.ignore", tc.entry),
				"That does not end this conflict: solve it. Only if a tool wrote it, you can instead remove it from the branch and close "+second+" again.")
		})
	}
}

func TestJoinConflictIgnoreDuringExecution(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"solve", "remove before consolidation", "remove after consolidation"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			const file = ".atl/skill-registry.md"
			p := parallelFixture(t, "true")
			p.list(items("t1", "t2", "t3"))
			for _, item := range []string{"t1", "t2", "t3"} {
				p.writer(item, "mkdir -p .atl; echo "+item+" > "+file+"; echo work > "+item+".txt")
			}
			id, main, branch := p.startParts()
			p.step("awaiting_close", id, "implement@t2")
			p.step("awaiting_close", id, "implement@t3")
			p.item(id, "t1")
			closeSecond := []string{"step", "complete", id, "implement@t2"}
			conflict := p.fails("join_conflict", closeSecond...)
			want(t, "new hidden folder", get(conflict, "error.details.ignore_entries"), "[.atl]")
			config := filepath.Join(p.dir, ".haro", "config.yaml")
			p.write(config, strings.Replace(p.read(config), "  ignore: []", "  ignore: [.atl]", 1))
			still := p.fails("join_conflict", closeSecond...)
			contains(t, "configured hint", get(still, "error.message"), file+" is in worktree.ignore, but the branch already has it", "remove the file from the branch and close implement@t2 again")
			if action != "remove before consolidation" {
				p.agent("consolidate@t2", "echo solution > "+file)
				p.step("awaiting_close", id, "consolidate@t2")
			}
			if action != "solve" {
				p.git("-C", main, "rm", "-r", ".atl")
				p.git("-C", main, "commit", "-qm", "Remove local registry")
			}
			if action == "remove before consolidation" {
				p.ok(closeSecond...)
			} else {
				p.ok("step", "complete", id, "consolidate@t2")
			}
			p.step("completed", id, "test@t2")
			if action == "solve" {
				p.fails("unclosed_changes", "step", "complete", id, "implement@t3")
				return
			}
			p.ok("step", "complete", id, "implement@t3")
			want(t, "branch has only project files", p.git("diff", "--name-only", "main", branch), "t1.txt\nt2.txt\nt3.txt")
		})
	}
}

func TestJoinConflictIgnoreDuringRepair(t *testing.T) {
	t.Parallel()
	const repair = "consolidate@t2"
	const file = ".atl/skill-registry.md"
	p, id, main := parallelConflictProject(t, "")
	p.fails("join_conflict", "step", "complete", id, "implement@t2")
	p.agent(repair, "echo joined > app.txt")
	p.closed(id, repair)
	p.ok("step", "reopen", id, repair, "--feedback", "repair the joined work")
	p.agent(repair, "mkdir -p .atl; echo repair > "+file)
	p.step("awaiting_close", id, repair)
	p.outsideCommit(main, file, "outside")
	conflict := p.fails("join_conflict", "step", "complete", id, repair)
	want(t, "repair ignore entry", get(conflict, "error.details.ignore_entries"), "[.atl]")
	contains(t, "repair hint", get(conflict, "error.message"), "Both sides created "+file, "where "+repair+" started",
		"That does not end this conflict: solve it. Only if a tool wrote it, you can instead remove it from the branch and close "+repair+" again.")
}
