//go:build !windows

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParallelWritingRestoresHookEdits(t *testing.T) {
	t.Parallel()
	for _, result := range []string{"refuse", "pass", "stage and refuse", "stage and pass", "kill", "format then refuse", "format then pass"} {
		t.Run(result, func(t *testing.T) {
			p := parallelFixture(t, "true")
			p.write("shared", "top\n2\n3\n4\n5\nbottom\n")
			p.write("deleted", "keep me\n")
			p.write("excluded", "base\n")
			config := filepath.Join(p.dir, ".haro/config.yaml")
			p.write(config, strings.Replace(p.read(config), "  ignore: []", "  ignore: [excluded]", 1))
			p.commit("hook fixtures")
			p.writer("t1", "sed 's/top/first/' shared > temp; mv temp shared; echo first > earlier")
			p.writer("t2", "sed 's/bottom/second/' shared > temp; mv temp shared; echo local > excluded")
			id, main, branch := p.startParts()
			p.step("awaiting_close", id, "implement@t2")
			dir := get(p.partStatus(id, "t2"), "worktree")
			p.item(id, "t1")
			hook := filepath.Join(p.dir, ".git", "hooks", "pre-commit")
			body := "echo formatted >> shared; echo formatted >> earlier; rm deleted; echo created > created\n"
			switch result {
			case "refuse":
				body += "echo hook-refused; exit 1\n"
			case "stage and refuse":
				body += "git add -A; echo staged-and-refused; exit 1\n"
			case "stage and pass":
				body += "git add -A\n"
			case "kill":
				body += "haro_pid=$(ps -o ppid= -p \"$PPID\"); kill -KILL $haro_pid \"$PPID\"\n"
			case "format then refuse", "format then pass":
				body = "grep -q formatted shared && exit 0\n" + body
				if result == "format then refuse" {
					body += "exit 1\n"
				}
			}
			if err := os.WriteFile(hook, []byte("#!/bin/sh\n"+body), 0755); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(result, "format then") || result == "stage and pass" {
				p.ok("step", "complete", id, "implement@t2")
				want(t, "formatted joined file", p.read(filepath.Join(main, "shared")), "first\n2\n3\n4\n5\nsecond\nformatted\n")
				want(t, "hook-created file joined", p.read(filepath.Join(main, "created")), "created\n")
				want(t, "excluded edit stays off the branch", p.read(filepath.Join(main, "excluded")), "base\n")
				p.partHistory(branch, "t1", "t2")
				return
			}
			var answer obj
			switch result {
			case "kill":
				if out, err := p.cmd("step", "complete", id, "implement@t2").CombinedOutput(); err == nil || !strings.Contains(err.Error(), "killed") {
					t.Fatalf("expected interrupted join, got %v: %s", err, out)
				}
				answer = p.ok("status", id)
			case "pass":
				answer = p.fails("commit_incomplete", "step", "complete", id, "implement@t2")
			default:
				answer = p.fails("commit_failed", "step", "complete", id, "implement@t2")
				contains(t, "hook output", get(answer, "error.message"), "refused")
			}
			p.partHistory(branch, "t1")
			want(t, "restored agent version", p.read(filepath.Join(dir, "shared")), "top\n2\n3\n4\n5\nsecond\n")
			want(t, "restored deletion", p.read(filepath.Join(dir, "deleted")), "keep me\n")
			want(t, "excluded tracked edit restored", p.read(filepath.Join(dir, "excluded")), "local\n")
			for _, name := range []string{"earlier", "created"} {
				if isThere(filepath.Join(dir, name)) {
					t.Fatalf("%s leaked into restored worktree", name)
				}
			}
			patch := filepath.Join(p.run(id), "attempts", "implement@t2", "1", "hook-changes.patch")
			contains(t, "patch reported", dump(answer), patch)
			contains(t, "hook edits preserved", p.read(patch), "a/shared", "a/earlier", "a/deleted", "b/created", "+formatted")
			if err := os.Remove(hook); err != nil {
				t.Fatal(err)
			}
			p.ok("step", "complete", id, "implement@t2")
			p.step("completed", id, "test@t2")
			p.partHistory(branch, "t1", "t2")
		})
	}
}

func TestParallelWritingUntrackedObstruction(t *testing.T) {
	t.Parallel()
	p := parallelFixture(t, "true")
	p.write(".gitignore", "local/\n")
	p.commit("ignore local directory")
	p.writer("t1", "echo earlier > local")
	p.writer("t2", "mkdir local; echo second > local/unsaved; echo code > second")
	id, main, branch := p.startParts()
	p.step("awaiting_close", id, "implement@t2")
	dir := get(p.partStatus(id, "t2"), "worktree")
	p.item(id, "t1")
	before := p.git("-C", dir, "status", "--porcelain", "--ignored")
	answer := p.fails("unclosed_changes", "step", "complete", id, "implement@t2")
	contains(t, "untracked obstruction reported", dump(answer), "local/unsaved")
	want(t, "unchanged index and workspace", p.git("-C", dir, "status", "--porcelain", "--ignored"), before)
	want(t, "untracked file survives", p.read(filepath.Join(dir, "local", "unsaved")), "second\n")
	want(t, "main unchanged", p.read(filepath.Join(main, "local")), "earlier\n")
	p.partHistory(branch, "t1")
}

func TestParallelWritingPartEvidenceDoesNotBlock(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"complete", "reopen", "skip"} {
		t.Run(action, func(t *testing.T) {
			p := parallelFixture(t, "true")
			p.write(".gitignore", "setup-link\nagent-link\nprivate/\n")
			config := filepath.Join(p.dir, ".haro/config.yaml")
			p.write(config, strings.Replace(p.read(config), "  setup: []", fmt.Sprintf("  setup: ['ln -s %q setup-link']", p.dir), 1))
			p.commit("ignore local files")
			p.writer("t1", "echo first > shared")
			p.writer("t2", "echo second > shared; ln -s /nonexistent agent-link; mkdir private; mkfifo private/pipe; echo data > private/unreadable")
			id, _, branch := p.startParts()
			p.step("awaiting_close", id, "implement@t2")
			dir := get(p.partStatus(id, "t2"), "worktree")
			if !isThere(filepath.Join(dir, "setup-link")) {
				t.Fatal("worktree setup did not create its link")
			}
			if err := os.Chmod(filepath.Join(dir, "private", "unreadable"), 0); err != nil {
				t.Fatal(err)
			}
			if action == "complete" {
				p.writer("t1", "echo first > first")
			}
			p.item(id, "t1")
			if action != "complete" {
				p.fails("join_conflict", "step", "complete", id, "implement@t2")
			}
			args := []string{"step", action, id, "implement@t2"}
			if action == "skip" {
				args = append(args, "--reason", "leave it out")
			}
			answer := dump(p.ok(args...))
			kept := dir
			if action == "reopen" {
				kept += ".kept-1-1"
			}
			contains(t, "links listed and folder kept", answer, "agent-link", "setup-link", kept, "could not save")
			if _, err := os.Lstat(filepath.Join(kept, "private", "pipe")); err != nil {
				t.Fatal(err)
			}
			if action == "complete" {
				p.partHistory(branch, "t1", "t2")
			} else {
				p.partHistory(branch, "t1")
			}
		})
	}
}
