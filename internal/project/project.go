// Package project creates the files a project needs to use Haro.
package project

import (
	"embed"
	"io/fs"
	"os"
	"path/filepath"
)

//go:embed all:template
var files embed.FS

//go:embed guide.md
var Guide string

// Init creates the missing files of .haro and returns the ones it created.
// Existing files are never changed.
func Init(root string) ([]string, error) {
	template, err := fs.Sub(files, "template")
	if err != nil {
		return nil, err
	}
	created := []string{}
	hadWorkflows := false
	if entries, err := os.ReadDir(filepath.Join(root, ".haro", "workflows")); err == nil {
		hadWorkflows = len(entries) > 0
	}
	err = fs.WalkDir(template, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name == "workflows/feature" && hadWorkflows {
				return fs.SkipDir // the example is only for new projects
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
