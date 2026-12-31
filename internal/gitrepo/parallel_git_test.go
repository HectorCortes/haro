package gitrepo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParallelGitMarkedSnapshot(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	repo := Repo{Dir: root}
	git := func(args ...string) string {
		t.Helper()
		out, err := repo.git(ctx, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(out, "\n")
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-b", "main")
	git("config", "user.name", "Parallel Git Test")
	git("config", "user.email", "parallel@example.invalid")
	git("config", "commit.gpgsign", "false")
	git("config", "core.autocrlf", "false")
	git("config", "merge.conflictStyle", "diff3")
	write(".gitattributes", "shared conflict-marker-size=11\n")
	write(".gitignore", "deleted-by-tip\n")
	for _, name := range []string{"shared", "deleted-by-tip", "deleted-by-part"} {
		write(name, "<<<<< literal\nbase\n")
	}
	write("local-edit", "base\n")
	write("local-deleted", "base\n")
	git("add", "-f", ".")
	git("commit", "-m", "base")
	base := git("rev-parse", "HEAD")
	git("checkout", "--detach", base)
	write("shared", "<<<<< literal\npart\n")
	write("deleted-by-tip", "part\n")
	git("rm", "deleted-by-part")
	git("commit", "-am", "part")
	saved := git("rev-parse", "HEAD")
	write("local-edit", "excluded edit\n")
	git("rm", "local-deleted")
	original, err := repo.PartSnapshot(ctx, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	git("reset", "--hard", saved)
	git("checkout", "main")
	write("shared", "<<<<< literal\ntip\n")
	write("deleted-by-part", "tip\n")
	git("rm", "deleted-by-tip")
	git("rm", "local-deleted")
	git("commit", "-am", "tip")
	tip := git("rev-parse", "HEAD")
	files, err := repo.ApplyPart(ctx, tip, saved, false)
	if err == nil || strings.Join(files, ",") != "deleted-by-part,deleted-by-tip,shared" {
		t.Fatalf("conflicts = %v (%v)", files, err)
	}
	for _, sample := range []struct{ ref, line string }{
		{":1:shared", "base"}, {":2:shared", "tip"}, {":3:shared", "part"},
		{":2:deleted-by-part", "tip"}, {":3:deleted-by-tip", "part"},
	} {
		if got := git("show", sample.ref); !strings.Contains(got, sample.line) {
			t.Fatalf("%s: %q", sample.ref, got)
		}
	}
	marked := string(mustReadMarkedFile(t, root, "shared"))
	for _, line := range []string{"<<<<<<<<<<<", "|||||||||||", "===========", ">>>>>>>>>>>", "<<<<< literal"} {
		if !strings.Contains(marked, line) {
			t.Fatalf("missing %q in %q", line, marked)
		}
	}
	if got := string(mustReadMarkedFile(t, root, "deleted-by-tip")); got != "part\n" {
		t.Fatalf("delete/modify: %q", got)
	}
	if got := string(mustReadMarkedFile(t, root, "deleted-by-part")); got != "tip\n" {
		t.Fatalf("modify/delete: %q", got)
	}
	marks, unmarked, err := repo.PartMarks(ctx, files)
	if err != nil || len(marks) != 1 || len(marks["shared"]) != 4 ||
		!slices.Equal(unmarked, []string{"deleted-by-part", "deleted-by-tip"}) {
		t.Fatalf("marks = %v, unmarked = %v (%v)", marks, unmarked, err)
	}
	if err := repo.RestoreExcludedPartEdits(ctx, base, original, tip, []string{"local-edit", "local-deleted"}); err != nil {
		t.Fatal(err)
	}
	if got := string(mustReadMarkedFile(t, root, "local-edit")); got != "excluded edit\n" {
		t.Fatalf("excluded edit: %q", got)
	}
	snapshot, err := repo.PartSnapshot(ctx, tip, nil)
	if err != nil {
		t.Fatal(err)
	}
	git("reset", "--mixed", snapshot)
	git("reset", "--soft", tip)
	if got := git("ls-files", "--unmerged"); got != "" {
		t.Fatalf("unmerged entries: %q", got)
	}
	if got := git("ls-files", "--", "deleted-by-tip"); got != "deleted-by-tip" {
		t.Fatalf("ignored delete/modify file lost from index: %q", got)
	}
	if got := string(mustReadMarkedFile(t, root, "shared")); got != marked {
		t.Fatalf("reset changed markers: %q", got)
	}
}

func mustReadMarkedFile(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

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
				files, err := partRepo.ApplyPart(ctx, tip, saved, false)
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
				if _, err := partRepo.ApplyPart(ctx, tip, saved, false); err != nil {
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
