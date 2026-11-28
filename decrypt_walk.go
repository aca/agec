package main

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// Group destinations by the configuration that owns their ciphertext so that
// even a scan across repositories holds only one checkout lock at a time.
type decryptProject struct {
	dirs  []string
	links map[string]string
	file  string // explicitly named regular ciphertext
}

type decryptScan struct {
	projects map[string]*decryptProject
	failures []error
}

func (s *decryptScan) project(dir string) (*decryptProject, error) {
	config, err := findRootConfig(dir)
	if errors.Is(err, ErrConfigurationNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p := s.projects[config]
	if p == nil {
		p = &decryptProject{links: make(map[string]string)}
		s.projects[config] = p
	}
	return p, nil
}

func (s *decryptScan) record(path string, err error) {
	if err == nil {
		return
	}
	if errors.Is(err, os.ErrPermission) || errors.Is(err, errAlreadyDecrypted) {
		log.Printf("skipping %q: %v", path, err)
		return
	}
	s.failures = append(s.failures, fmt.Errorf("%q: %w", path, err))
}

func (s *decryptScan) addDir(dir string) {
	p, err := s.project(dir)
	if p != nil {
		p.dirs = append(p.dirs, dir)
	}
	s.record(dir, err)
}

func (s *decryptScan) addLink(path, target string) error {
	if filepath.Ext(target) != ".age" {
		return nil
	}
	p, err := s.project(filepath.Dir(target))
	if err != nil || p == nil {
		return err
	}
	// Preserve the local .age alias when its plaintext can use the same cache.
	// Other names and cross-project links select the canonical plaintext.
	output := target
	if filepath.Ext(path) == ".age" {
		owner, err := findRootConfig(filepath.Dir(path))
		if err != nil && !errors.Is(err, ErrConfigurationNotFound) {
			return err
		}
		if s.projects[owner] == p {
			output = path
		}
	}
	p.links[output] = target
	return nil
}

func (s *decryptScan) walk(root string) {
	visited := make(map[string]bool)
	pending := []string{root}
	for len(pending) > 0 {
		dir := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if visited[dir] || isStorePath(dir) {
			continue
		}
		s.addDir(dir)
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				s.record(path, err)
				return nil
			}
			if entry.IsDir() {
				if visited[path] || isStorePath(entry.Name()) {
					return filepath.SkipDir
				}
				visited[path] = true
				return nil
			}
			if entry.Name() == defaultConfigFilename && filepath.Dir(path) != dir {
				s.addDir(filepath.Dir(path))
			}
			if entry.Type()&os.ModeSymlink == 0 {
				return nil
			}
			info, err := os.Stat(path)
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
				// Includes the dangling plaintext links in a fresh checkout.
				return nil
			}
			if err != nil {
				s.record(path, err)
				return nil
			}
			target, err := filepath.EvalSymlinks(path)
			if err != nil {
				s.record(path, err)
			} else if !isStorePath(target) {
				if info.IsDir() {
					pending = append(pending, target)
				} else if info.Mode().IsRegular() {
					s.record(path, s.addLink(path, target))
				}
			}
			return nil
		})
		s.record(dir, err)
	}
}

func runDecrypt(opts *decryptOpt, arg string) error {
	path, err := filepath.Abs(arg)
	if err != nil {
		return err
	}
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	scan := decryptScan{projects: make(map[string]*decryptProject)}
	if info.IsDir() {
		if opts.ctx != nil && path == target {
			// An ordinary directory argument still selects the caller's subtree.
			if _, err := opts.ctx.secretsIn(target); err != nil {
				return err
			}
		}
		scan.walk(target)
	} else {
		entry, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if entry.Mode()&os.ModeSymlink != 0 {
			parent, err := filepath.EvalSymlinks(filepath.Dir(path))
			if err != nil {
				return err
			}
			if err := scan.addLink(filepath.Join(parent, filepath.Base(path)), target); err != nil {
				return err
			}
		} else {
			if path == target {
				if opts.ctx == nil {
					return ErrConfigurationNotFound
				}
				if _, err := opts.ctx.pathsFor(strings.TrimSuffix(target, ".age")); err != nil {
					return err
				}
			}
			p, err := scan.project(filepath.Dir(target))
			if err != nil {
				return err
			}
			if p != nil {
				p.file = target
			}
		}
	}
	if len(scan.projects) == 0 && len(scan.failures) == 0 {
		if !info.IsDir() {
			return fmt.Errorf("%q does not point to a tracked ciphertext", arg)
		}
		return ErrConfigurationNotFound
	}
	for _, config := range slices.Sorted(maps.Keys(scan.projects)) {
		project := scan.projects[config]
		if err := scan.decrypt(opts, config, project, info.IsDir()); err != nil {
			scan.failures = append(scan.failures, fmt.Errorf("%q: %w", config, err))
		}
	}
	return errors.Join(scan.failures...)
}

func (s *decryptScan) decrypt(opts *decryptOpt, config string, project *decryptProject, directory bool) error {
	ctx := &Context{RootDir: filepath.Dir(config), RootConfig: config}
	if err := ctx.locateStore(); err != nil {
		return err
	}
	unlock, err := ctx.lockConfig()
	if err != nil {
		return err
	}
	defer unlock()

	files := make(map[string]string)
	for _, dir := range project.dirs {
		paths, err := ctx.secretsIn(dir)
		if err != nil {
			return err
		}
		for _, path := range paths {
			file := filepath.Join(dir, path+".age")
			entry, err := os.Lstat(file)
			if err == nil && entry.Mode()&os.ModeSymlink != 0 {
				// A ciphertext link is selected using its resolved registration below.
				_, err = os.Stat(file)
				s.record(file, err)
				continue
			}
			files[file] = file
		}
	}
	if project.file != "" {
		files[project.file] = project.file
	}
	for output, target := range project.links {
		rel, err := filepath.Rel(ctx.RootDir, strings.TrimSuffix(target, ".age"))
		if err != nil {
			return err
		}
		if _, err := ctx.Config.GetSecret(rel); err != nil {
			if !directory {
				return fmt.Errorf("%q does not point to a tracked ciphertext", target)
			}
			continue
		}
		files[output] = target
	}
	if len(files) > 0 && len(opts.Identities) == 0 {
		if err := opts.loadIdentities(); err != nil {
			return err
		}
	}
	opts.ctx = ctx
	for _, file := range slices.Sorted(maps.Keys(files)) {
		err := decryptFile(opts, file, files[file], directory)
		if !directory {
			return err
		}
		s.record(file, err)
	}
	return nil
}
