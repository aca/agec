package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const localDir = ".agec"

// A tracked link must resolve to the same logical secret in every checkout,
// including linked worktrees, where .git is a file. The local store link is
// ignored by Git and points at this worktree's private directory.
type secretPaths struct {
	work   string
	rel    string
	cache  string
	link   string
	legacy string
}

func isStorePath(path string) bool {
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		if strings.EqualFold(part, ".git") || strings.EqualFold(part, localDir) {
			return true
		}
	}
	return false
}

func (ctx *Context) pathsFor(name string) (secretPaths, error) {
	var p secretPaths
	abs, err := filepath.Abs(name)
	if err != nil {
		return p, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return p, err
	}
	root, err := filepath.EvalSymlinks(ctx.RootDir)
	if err != nil {
		return p, err
	}
	p.work = filepath.Join(parent, filepath.Base(abs))
	p.rel, err = filepath.Rel(root, p.work)
	if err != nil {
		return p, err
	}
	if !filepath.IsLocal(p.rel) || p.rel == "." || strings.EqualFold(p.rel, defaultConfigFilename) {
		return p, fmt.Errorf("invalid secret path %q", name)
	}
	if isStorePath(p.rel) {
		return p, fmt.Errorf("reserved secret path %q", name)
	}
	p.cache = filepath.Join(ctx.SecretStorePath, p.rel)
	p.legacy = filepath.Join(root, ".git", "agec", "objects", p.rel)
	p.link = filepath.Join(root, localDir, "store", p.rel)
	return p, nil
}

// privateDirs also tightens permissions on caches made by older agec builds.
func privateDirs(base, rel string) error {
	if !filepath.IsLocal(rel) {
		return fmt.Errorf("invalid cache directory %q", rel)
	}
	dir := base
	for _, component := range strings.Split(rel, string(filepath.Separator)) {
		dir = filepath.Join(dir, component)
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("expected a directory at %q", dir)
		}
		if info.Mode() != os.ModeDir|0700 {
			if err := os.Chmod(dir, 0700); err != nil {
				return err
			}
		}
	}
	return nil
}

func (ctx *Context) prepareStore(p secretPaths) error {
	rel, err := filepath.Rel(ctx.GitDir, filepath.Dir(p.cache))
	if err != nil {
		return err
	}
	if err := privateDirs(ctx.GitDir, rel); err != nil {
		return err
	}
	if err := privateDirs(ctx.RootDir, localDir); err != nil {
		return err
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(ctx.RootDir, localDir))
	if err != nil {
		return err
	}
	// Keep the machine-specific link out of the index, even on the first git add.
	ignore := filepath.Join(dir, ".gitignore")
	info, err := os.Lstat(ignore)
	switch {
	case errors.Is(err, os.ErrNotExist):
		err = atomicWrite(ignore, 0600, func(w io.Writer) error {
			_, err := io.WriteString(w, "*\n")
			return err
		})
		if err != nil {
			return err
		}
	case err != nil:
		return err
	case !info.Mode().IsRegular() || info.Size() != 2:
		return fmt.Errorf("invalid ignore file %q", ignore)
	default:
		data, err := os.ReadFile(ignore)
		if err != nil {
			return err
		}
		if string(data) != "*\n" {
			return fmt.Errorf("unexpected contents of %q", ignore)
		}
	}

	store := filepath.Join(dir, "store")
	target, err := filepath.Rel(dir, ctx.SecretStorePath)
	if err != nil {
		return err
	}
	if err := os.Symlink(target, store); !errors.Is(err, os.ErrExist) {
		return err
	}
	existing, err := os.Readlink(store)
	if err != nil {
		return err
	}
	if existing != target {
		return fmt.Errorf("%q points to an unexpected store; remove the local link to rebuild it", store)
	}
	return nil
}

func (p secretPaths) workLink() (string, error) {
	target, err := os.Readlink(p.work)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(p.work), target)
	}
	if target != p.link && target != p.legacy {
		return "", fmt.Errorf("unexpected secret symlink %q", p.work)
	}
	return target, nil
}

func (p secretPaths) installLink() error {
	target, err := filepath.Rel(filepath.Dir(p.work), p.link)
	if err != nil {
		return err
	}
	if existing, err := os.Readlink(p.work); err == nil && existing == target {
		return nil
	}
	dir, err := os.MkdirTemp(filepath.Dir(p.work), ".agec-link-*")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	tmp := filepath.Join(dir, "link")
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Rename(tmp, p.work)
}
