package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/samber/lo"
	"github.com/spf13/cobra"
)

// stageFile closes and syncs the temporary file before returning it for publication.
func stageFile(dst string, mode os.FileMode, write func(io.Writer) error) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(dst), ".agec-tmp-*")
	if err != nil {
		return "", err
	}
	if err = write(f); err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func atomicWrite(dst string, mode os.FileMode, write func(io.Writer) error) error {
	tmp, err := stageFile(dst, mode, write)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Rename(tmp, dst)
}

func newGroupsCmd(ctx *Context) *cobra.Command {
	cmd := &cobra.Command{
		Use:           "groups",
		Hidden:        true,
		SilenceUsage:  true,
		SilenceErrors: true,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if ctx == nil {
				return ErrConfigurationNotFound
			}
			return nil
		},
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				for _, g := range ctx.Config.Groups {
					fmt.Println(g.Name)
				}
			} else {
				user := args[0]
				for _, g := range ctx.Config.Groups {
					if lo.Contains(g.Members, user) {
						fmt.Println(g.Name)
					}
				}
			}
			return nil
		},
		ValidArgsFunction: UserCompletion(ctx),
	}

	return cmd
}
