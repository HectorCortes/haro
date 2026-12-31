package gitrepo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParallelGitOperations(t *testing.T) {
	for _, trial := range []string{"restore", "unrelated", "overlap", "identical"} {
		t.Run(trial, func(t *testing.T) {
			root := t.TempDir()
			ctx := context.Background()
			repo := Repo{Dir: root}
			git := func(dir string, success bool, args ...string) string {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = dir
				out, err := cmd.CombinedOutput()
				if (err == nil) != success {
					t.Fatalf("git %v: %s (%v)", args, out, err)
				}
				return strings.TrimSpace(string(out))
			}
			write := func(dir, name, value string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(value+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			check := func(dir, name, value string) {
				t.Helper()
				got, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil || string(got) != value+"\n" {
					t.Fatalf("%s: got %q, want %q (%v)", name, got, value, err)
				}
			}
			git(root, true, "init", "-b", "main")
			git(root, true, "config", "user.name", "Parallel Git Test")
			git(root, true, "config", "user.email", "parallel@example.invalid")
			git(root, true, "config", "commit.gpgsign", "false")
			git(root, true, "config", "core.autocrlf", "false")
			write(root, "shared", "base")
			write(root, "local", "base")
			git(root, true, "add", ".")
			git(root, true, "commit", "-m", "base")
			base := git(root, true, "rev-parse", "HEAD")
			part := filepath.Join(root, "part")
			partRepo := Repo{Dir: part}
			git(root, true, "worktree", "add", "--detach", part, base)
			write(part, "shared", "part")
			write(part, "new", "new")
			git(part, true, "add", ".")
			git(part, true, "commit", "-m", "part")
			saved := git(part, true, "rev-parse", "HEAD")
			if trial == "restore" {
				// A tracked file can be excluded through worktree.ignore.
				write(part, "local", "excluded local edits")
				original, err := partRepo.PartSnapshot(ctx, base, []string{"local"})
				if err != nil {
					t.Fatal(err)
				}
				if err := partRepo.ResetPart(ctx, "--mixed", original); err != nil {
					t.Fatal(err)
				}
				write(root, "shared", "main")
				git(root, true, "commit", "-am", "main")
				tip := git(root, true, "rev-parse", "HEAD")
				files, err := partRepo.ApplyPart(ctx, tip, saved)
				if err == nil || len(files) != 1 || files[0] != "shared" {
					t.Fatalf("expected conflict in shared, got %v (%v)", files, err)
				}
				if err := partRepo.RestorePart(ctx, base, original); err != nil {
					t.Fatal(err)
				}
				check(part, "shared", "part")
				check(part, "new", "new")
				check(part, "local", "excluded local edits")
				if got := git(part, true, "status", "--porcelain"); got != "M local\n M shared\n?? new" {
					t.Fatalf("unexpected restored status: %q", got)
				}
				return
			}
			if trial == "identical" {
				write(root, "shared", "part")
				write(root, "new", "new")
				git(root, true, "add", ".")
				git(root, true, "commit", "-m", "same work")
				tip := git(root, true, "rev-parse", "HEAD")
				if _, err := partRepo.ApplyPart(ctx, tip, saved); err != nil {
					t.Fatal(err)
				}
				if got := git(part, true, "status", "--porcelain"); got != "" {
					t.Fatalf("identical work produced changes: %q", got)
				}
				return
			}
			if trial == "unrelated" {
				write(root, "local", "uncommitted")
				if err := repo.AdvancePart(ctx, repo, "main", base, saved); err != nil {
					t.Fatal(err)
				}
				check(root, "local", "uncommitted")
				check(root, "shared", "part")
				return
			}
			write(root, "shared", "uncommitted")
			if err := repo.AdvancePart(ctx, repo, "main", base, saved); err == nil {
				t.Fatal("overlapping edits should prevent fast-forward")
			}
			check(root, "shared", "uncommitted")
			if got := git(root, true, "rev-parse", "HEAD"); got != base {
				t.Fatalf("ref changed to %s", got)
			}
		})
	}
}
