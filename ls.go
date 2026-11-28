package main

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"
)

type lsOpt struct {
	ctx *Context
}

// secretsIn returns tracked plaintext paths relative to a directory in this configuration.
func (ctx *Context) secretsIn(dir string) ([]string, error) {
	root, err := filepath.EvalSymlinks(ctx.RootDir)
	if err != nil {
		return nil, err
	}
	dirFromRoot, err := filepath.Rel(root, dir)
	if err != nil {
		return nil, err
	}
	if !filepath.IsLocal(dirFromRoot) {
		return nil, fmt.Errorf("directory %q is outside %q", dir, root)
	}

	var paths []string
	for _, secret := range ctx.Config.Secrets {
		if !filepath.IsLocal(secret.Path) || filepath.Clean(secret.Path) == "." {
			return nil, fmt.Errorf("invalid tracked path %q", secret.Path)
		}
		rel, err := filepath.Rel(dirFromRoot, secret.Path)
		if err != nil {
			return nil, err
		}
		if rel != "." && filepath.IsLocal(rel) {
			paths = append(paths, rel)
		}
	}
	return paths, nil
}

func runLs(opts *lsOpt) error {
	dir, err := filepath.EvalSymlinks(opts.ctx.WorkingDir)
	if err != nil {
		return err
	}
	paths, err := opts.ctx.secretsIn(dir)
	if err != nil {
		return err
	}
	for _, path := range paths {
		fmt.Println(path)
	}
	return nil
}

func newLsCmd(ctx *Context) *cobra.Command {
	opts := &lsOpt{
		ctx: ctx,
	}

	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List encrypted files under the current directory",
		Example: `  # re-encrypt all secrets under current directory
  agec ls | xargs -I{} agec encrypt --force {}

  # decrypt all secrets under current directory
  agec decrypt .`,
		SilenceUsage:  true,
		SilenceErrors: true,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if ctx == nil {
				return ErrConfigurationNotFound
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return runLs(opts)
		},
		ValidArgsFunction: SecretCompletion(ctx),
	}

	return cmd
}
