package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

type Context struct {
	Debug              bool
	IdentityFile       string
	DefaultUsers       []string
	DefaultGroups      []string
	RootDir            string
	RootConfig         string
	WorkingDir         string
	GitDir             string
	SecretStorePath    string
	previousRecipients map[string][]string

	Config *Config
}

func initContext() (*Context, error) {
	var err error

	ctx := &Context{
		DefaultUsers:  []string{},
		DefaultGroups: []string{},
	}

	ctx.WorkingDir, err = os.Getwd()
	if err != nil {
		return nil, err
	}

	rootConfig, err := ctx.getRootConfig()
	if err != nil {
		return nil, err
	}

	if os.Getenv("AGEC_USERS") != "" {
		ctx.DefaultUsers = strings.Split(os.Getenv("AGEC_USERS"), ",")
	}
	if os.Getenv("AGEC_GROUPS") != "" {
		ctx.DefaultGroups = strings.Split(os.Getenv("AGEC_GROUPS"), ",")
	}

	ctx.RootDir = filepath.Dir(rootConfig)
	ctx.RootConfig = rootConfig
	if err := ctx.readConfig(); err != nil {
		return nil, err
	}
	return ctx, nil
}

func (ctx *Context) readConfig() error {
	data, err := os.ReadFile(ctx.RootConfig)
	if err != nil {
		return err
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return err
	}
	ctx.Config = &cfg
	ctx.previousRecipients = make(map[string][]string, len(cfg.Secrets))
	for _, s := range cfg.Secrets {
		ctx.previousRecipients[s.Path], _ = cfg.recipientKeys(s.Users, s.Groups)
	}
	return nil
}

func (ctx *Context) locateStore() error {
	gitPath := func(flag string) (string, error) {
		// The config can be nested below an as-yet unknown checkout root.
		// Limit the ownership exception to this read-only path lookup.
		out, err := exec.Command("git", "-c", "safe.directory=*", "-C", ctx.RootDir, "rev-parse", flag).Output()
		if err != nil {
			return "", fmt.Errorf("git rev-parse %s: %w", flag, err)
		}
		return strings.TrimSuffix(string(out), "\n"), nil
	}
	dir, err := gitPath("--absolute-git-dir")
	if err != nil {
		return err
	}
	prefix, err := gitPath("--show-prefix")
	if err != nil {
		return err
	}
	ctx.GitDir = dir
	ctx.SecretStorePath = filepath.Join(dir, "agec", "objects", prefix)
	return nil
}

func (ctx *Context) WriteConfigFile() error {
	var affected []string
	for i := range ctx.Config.Secrets {
		s := &ctx.Config.Secrets[i]
		keys, _ := ctx.Config.recipientKeys(s.Users, s.Groups)
		if old, ok := ctx.previousRecipients[s.Path]; ok && !slices.Equal(old, keys) {
			s.NeedsReencrypt = true
			affected = append(affected, s.Path)
		}
	}
	b, err := yaml.Marshal(ctx.Config)
	if err != nil {
		return err
	}

	if err := atomicWrite(ctx.RootConfig, 0600, func(w io.Writer) error {
		_, err := w.Write(b)
		return err
	}); err != nil {
		return err
	}
	for _, path := range affected {
		fmt.Fprintf(os.Stderr, "recipients changed for %q; run agec encrypt on this file before committing\n", path)
	}
	return nil
}

var ErrConfigurationNotFound = errors.New("failed to find root config, reached max depth")

func (ctx *Context) getRootConfig() (string, error) {
	d := ctx.WorkingDir
	for i := 0; i < 50; i++ {
		fpath := filepath.Join(d, defaultConfigFilename)
		_, err := os.Lstat(fpath)
		if err == nil {
			return fpath, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}

		parent := filepath.Dir(d)
		if d == parent {
			return "", ErrConfigurationNotFound
		}
		d = parent
	}
	return "", ErrConfigurationNotFound
}
