package engine

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/HectorCortes/haro/internal/gitrepo"
	"github.com/HectorCortes/haro/internal/store"
	"github.com/HectorCortes/haro/internal/workflow"
)

// Steps that run at the same time create and delete the folders above theirs.
func TestScratchFoldersOfSimultaneousSteps(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{root: filepath.Join(base, "repo")}
	for _, dir := range []string{e.state(), filepath.Join(base, "haro")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for _, id := range []string{"one", "two"} {
		for _, step := range []string{"a", "b", "c"} {
			s := &session{Engine: e, exec: &store.Execution{ID: id}, wt: gitrepo.Repo{Dir: filepath.Join(base, "haro", "worktrees", "p", id)},
				flow: &workflow.Workflow{Steps: []workflow.Step{{ID: step, Type: workflow.Agent}}}, steps: []store.Step{{ID: step, Status: completed}}}
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 20 {
					dir, err := s.prepareScratch(context.Background(), step, time.Hour)
					if err != nil {
						t.Error(err)
						return
					}
					file := filepath.Join(dir, "x")
					if exists(file) {
						t.Errorf("%s/%s got a folder in use", id, step)
					}
					if err := os.WriteFile(file, nil, 0o600); err != nil {
						t.Error(err)
					}
					if warnings := s.cleanScratch(context.Background()); len(warnings) > 0 || exists(dir) {
						t.Errorf("not deleted: %v", warnings)
					}
				}
			}()
		}
	}
	wg.Wait()
	if left, _ := os.ReadDir(filepath.Join(base, "haro", scratchHome)); len(left) != 1 || left[0].Name() != ".gitignore" {
		t.Errorf("left behind: %v", left)
	}
}
