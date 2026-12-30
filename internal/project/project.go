// Package project creates the files a project needs to use Haro.
package project

import (
	"embed"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

//go:embed all:template
var files embed.FS

//go:embed guide.md
var Guide string

var (
	ErrNotIncluded = errors.New("workflow is not included")
	ErrExists      = errors.New("workflow already exists")
)

// Included lists the workflow templates shipped with Haro.
func Included() []string {
	// The embedded tree always contains this directory.
	entries, _ := files.ReadDir("template/workflows")
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	return names
}

// Init creates the missing files of .haro and returns the ones it created.
// Existing files are never changed.
func Init(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, ".haro", "workflows"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return copyTemplate(root, ".", len(entries) > 0)
}

// AddWorkflow installs one included workflow in a new directory.
func AddWorkflow(root, name string) ([]string, error) {
	if !slices.Contains(Included(), name) {
		return nil, ErrNotIncluded
	}
	workflows := filepath.Join(root, ".haro", "workflows")
	if err := os.MkdirAll(workflows, 0o755); err != nil {
		return nil, err
	}
	dir := filepath.Join(workflows, name)
	if err := os.Mkdir(dir, 0o755); errors.Is(err, fs.ErrExist) {
		return nil, ErrExists
	} else if err != nil {
		return nil, err
	}
	created, err := copyTemplate(root, "workflows/"+name, false)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	return created, nil
}

func copyTemplate(root, start string, skipWorkflows bool) ([]string, error) {
	template, err := fs.Sub(files, "template")
	if err != nil {
		return nil, err
	}
	created := []string{}
	err = fs.WalkDir(template, start, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name == "workflows" && skipWorkflows {
				return fs.SkipDir
			}
			return os.MkdirAll(filepath.Join(root, ".haro", filepath.FromSlash(name)), 0o755)
		}
		data, err := fs.ReadFile(template, name)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(root, ".haro", filepath.FromSlash(name)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if os.IsExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		created = append(created, ".haro/"+name)
		_, err = f.Write(data)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		return err
	})
	return created, err
}
