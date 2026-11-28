package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"

	"filippo.io/age"
	"github.com/spf13/cobra"
)

type encryptOpt struct {
	Users   []string
	Groups  []string
	FileArg string
	Force   bool

	ctx *Context
}

func runEncrypt(opts *encryptOpt) error {
	ctx := opts.ctx
	p, err := ctx.pathsFor(opts.FileArg)
	if err != nil {
		return err
	}
	secret, lookupErr := ctx.Config.GetSecret(p.rel)
	if lookupErr != nil {
		secret = Secret{Path: p.rel, Users: opts.Users, Groups: opts.Groups}
	} else if len(opts.Users) != 0 || len(opts.Groups) != 0 {
		if !slices.Equal(opts.Users, secret.Users) || !slices.Equal(opts.Groups, secret.Groups) {
			return fmt.Errorf("use agec chown to change recipients for %q", opts.FileArg)
		}
	}
	encrypted := p.work + ".age"
	dst, err := os.Lstat(encrypted)
	if err == nil {
		if !dst.Mode().IsRegular() {
			return fmt.Errorf("expected a regular ciphertext at %q", encrypted)
		}
		if !opts.Force && !secret.NeedsReencrypt {
			if lookupErr != nil {
				return fmt.Errorf("ciphertext %q already exists; use --force to replace it", encrypted)
			}
			if _, err := p.workLink(); err != nil {
				return fmt.Errorf("ciphertext already exists for %q; check the plaintext and use --force to re-encrypt: %w", opts.FileArg, err)
			}
			log.Printf("skipping %q. Use --force to re-encrypt file", opts.FileArg)
			return nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	recs, err := ctx.Config.GetRecipients(secret.Users, secret.Groups)
	if err != nil {
		return err
	}

	source, err := ctx.plaintextSource(p)
	if err != nil {
		return err
	}
	plain, err := os.Open(source)
	if err != nil {
		return err
	}
	defer plain.Close()

	var cached string
	if source != p.cache {
		cached, err = stageFile(p.cache, 0600, func(w io.Writer) error {
			_, err := io.Copy(w, plain)
			return err
		})
		if err != nil {
			return err
		}
		defer os.Remove(cached)
		snapshot, err := os.Open(cached)
		if err != nil {
			return err
		}
		defer snapshot.Close()
		plain = snapshot
	} else if err := plain.Chmod(0600); err != nil {
		return err
	}

	tmp, err := stageFile(encrypted, 0644, func(w io.Writer) error {
		writer, err := age.Encrypt(w, recs...)
		if err != nil {
			return err
		}
		if _, err := io.Copy(writer, plain); err != nil {
			return err
		}
		return writer.Close()
	})
	if err != nil {
		return err
	}
	defer os.Remove(tmp)

	if cached != "" {
		if err := os.Rename(cached, p.cache); err != nil {
			return err
		}
	}
	if err := p.installLink(); err != nil {
		return err
	}
	if err := os.Rename(tmp, encrypted); err != nil {
		return err
	}
	secret.NeedsReencrypt = false
	ctx.Config.SaveSecret(secret)
	if err := ctx.WriteConfigFile(); err != nil {
		return err
	}
	if source == p.legacy && source != p.cache {
		if err := os.Remove(source); err != nil {
			return err
		}
	}
	fmt.Printf("encrypted %q\n", opts.FileArg+".age")
	return nil
}

func (ctx *Context) plaintextSource(p secretPaths) (string, error) {
	info, err := os.Lstat(p.work)
	if err != nil {
		return "", err
	}
	source := p.work
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := p.workLink()
		if err != nil {
			return "", err
		}
		source = p.cache
		if target == p.legacy {
			source = p.legacy
		}
	} else if !info.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular secret at %q", p.work)
	}
	if err := ctx.prepareStore(p); err != nil {
		return "", err
	}
	// Only accept regular input, including the target of a managed link.
	resolved, err := filepath.EvalSymlinks(source)
	if err != nil {
		return "", err
	}
	if resolved != source {
		return "", fmt.Errorf("unexpected symlink in %q", source)
	}
	info, err = os.Lstat(source)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("expected a regular secret at %q", source)
	}
	return source, nil
}

func newEncryptCmd(ctx *Context) *cobra.Command {
	opts := &encryptOpt{
		ctx: ctx,
	}

	cmd := &cobra.Command{
		Use:   "encrypt",
		Short: "Encrypt and track secrets",
		Example: `  # john, merry can decrypt secret
  agec encrypt -u john,merry secret.txt

  # members of "admin" group or john can decrypt secret
  agec encrypt -g admin -u john secret.txt

  # set default user/group arguments by setting environment variable
  # AGEC_USERS, AGEC_GROUPS.
  AGEC_GROUPS=admin,devops agec encrypt secret.txt

  # re-encrypt all secrets under current directory
  agec ls | xargs -I{} agec encrypt {} --force`,

		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ExactArgs(1),
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if ctx == nil {
				return ErrConfigurationNotFound
			}

			if opts.Users == nil {
				opts.Users = ctx.DefaultUsers
			}

			if opts.Groups == nil {
				opts.Groups = ctx.DefaultGroups
			}

			opts.FileArg = args[0]
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return runEncrypt(opts)
		},
	}

	f := cmd.Flags()
	f.StringSliceVarP(&opts.Users, "user", "u", nil, "List of users")
	f.StringSliceVarP(&opts.Groups, "group", "g", nil, "List of groups")
	f.BoolVarP(&opts.Force, "force", "f", false, "Overwrite the existing ciphertext")

	cmd.RegisterFlagCompletionFunc("user", UserCompletion(ctx))
	cmd.RegisterFlagCompletionFunc("group", GroupCompletion(ctx))

	return cmd
}
