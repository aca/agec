package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"github.com/spf13/cobra"
)

type decryptOpt struct {
	IdentityFile string
	Identities   []age.Identity
	Force        bool
	ctx          *Context
}

var errAlreadyDecrypted = errors.New("already decrypted; use --force to replace local edits")

func runDecrypt(opts *decryptOpt, arg string) error {
	arg, err := filepath.Abs(arg)
	if err != nil {
		return err
	}
	info, err := os.Stat(arg)
	if err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(opts.ctx.RootDir)
	if err != nil {
		return err
	}
	tracked := make(map[string]bool, len(opts.ctx.Config.Secrets))
	for _, secret := range opts.ctx.Config.Secrets {
		if filepath.IsLocal(secret.Path) {
			tracked[filepath.Join(root, secret.Path+".age")] = true
		}
	}
	if info.IsDir() {
		return decryptDirectory(opts, arg, tracked)
	}
	source := arg
	entry, err := os.Lstat(arg)
	if err != nil {
		return err
	}
	if entry.Mode()&os.ModeSymlink != 0 {
		source, err = filepath.EvalSymlinks(arg)
		if err != nil {
			return err
		}
		if !tracked[source] {
			return fmt.Errorf("%q does not point to a tracked ciphertext", arg)
		}
	}
	if err := opts.loadIdentities(); err != nil {
		return err
	}
	return decryptFile(opts, arg, source, false)
}

func decryptDirectory(opts *decryptOpt, arg string, tracked map[string]bool) error {
	dir, err := filepath.EvalSymlinks(arg)
	if err != nil {
		return err
	}
	paths, err := opts.ctx.secretsIn(dir)
	if err != nil {
		return err
	}
	files := make(map[string]string, len(paths))
	for _, path := range paths {
		file := filepath.Join(dir, path+".age")
		files[file] = file
	}

	var failures []error
	recordError := func(path string, err error) {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, errAlreadyDecrypted) {
			log.Printf("skipping %q: %v", path, err)
		} else {
			failures = append(failures, fmt.Errorf("%q: %w", path, err))
		}
	}
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			recordError(path, err)
			return nil
		}
		if entry.IsDir() && (strings.EqualFold(entry.Name(), ".git") || strings.EqualFold(entry.Name(), localDir)) {
			return filepath.SkipDir
		}
		if entry.Type()&os.ModeSymlink == 0 || filepath.Ext(path) != ".age" {
			return nil
		}
		source, err := filepath.EvalSymlinks(path)
		if err != nil {
			delete(files, path)
			recordError(path, err)
		} else if tracked[source] {
			files[path] = source
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(files) != 0 {
		if err := opts.loadIdentities(); err != nil {
			return err
		}
	}
	for _, file := range slices.Sorted(maps.Keys(files)) {
		if err := decryptFile(opts, file, files[file], true); err != nil {
			recordError(file, err)
		}
	}
	return errors.Join(failures...)
}

func decryptFile(opts *decryptOpt, file, source string, fromDirectory bool) error {
	if filepath.Ext(file) != ".age" {
		return fmt.Errorf("%q is not a valid encrypted file", file)
	}
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%q is not a regular file", source)
	}
	plain := strings.TrimSuffix(file, ".age")
	p, err := opts.ctx.pathsFor(plain)
	if err != nil {
		return err
	}
	if fromDirectory && p.work != plain {
		return fmt.Errorf("tracked path %q goes through a redirected directory", plain)
	}
	if source != file {
		target := strings.TrimSuffix(source, ".age")
		paths, err := opts.ctx.pathsFor(target)
		if err != nil {
			return err
		}
		if paths.work != target {
			return fmt.Errorf("ciphertext target %q goes through a redirected directory", source)
		}
	}
	if err := opts.ctx.prepareStore(p); err != nil {
		return err
	}

	var oldCache string
	info, err = os.Lstat(p.work)
	managedLink := false
	if err == nil {
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := p.workLink()
			if err != nil {
				return err
			}
			managedLink = target == p.link || target == p.cache
			if target == p.legacy && p.legacy != p.cache {
				// Old nested configurations kept a separate cache below the config root.
				resolved, err := filepath.EvalSymlinks(target)
				switch {
				case errors.Is(err, os.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
				case err != nil:
					return err
				case resolved != target:
					return fmt.Errorf("existing plaintext at %q; refusing to replace it", p.work)
				default:
					legacyInfo, err := os.Lstat(target)
					if err != nil {
						return err
					}
					if !legacyInfo.Mode().IsRegular() {
						return fmt.Errorf("invalid legacy cache %q", target)
					}
					if !opts.Force {
						return fmt.Errorf("%s: %w", p.work, errAlreadyDecrypted)
					}
					oldCache = target
				}
			}
		case !info.Mode().IsRegular() || !opts.Force || source != file:
			return fmt.Errorf("existing file at %q; refusing to replace it", p.work)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info, err := os.Lstat(p.cache); err == nil {
		if managedLink && info.Mode().IsRegular() && !opts.Force {
			return fmt.Errorf("%s: %w", p.work, errAlreadyDecrypted)
		}
		if !info.Mode().IsRegular() || !opts.Force {
			return fmt.Errorf("existing cache at %q; use --force to re-decrypt a regular file", p.cache)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	f, err := os.Open(source)
	if err != nil {
		return err
	}
	defer f.Close()

	ager, err := age.Decrypt(f, opts.Identities...)
	if err != nil {
		return fmt.Errorf("failed to decrypt %q: %v", file, err)
	}

	if err := atomicWrite(p.cache, 0600, func(w io.Writer) error {
		_, err := io.Copy(w, ager)
		return err
	}); err != nil {
		return fmt.Errorf("decrypting %q: %w", file, err)
	}

	if err := p.installLink(); err != nil {
		return err
	}
	if oldCache != "" {
		if err := os.Remove(oldCache); err != nil {
			return err
		}
	}
	fmt.Printf("decrypted %q\n", p.work)
	return nil
}

func newDecryptCmd(ctx *Context) *cobra.Command {
	opts := &decryptOpt{
		ctx: ctx,
	}
	cmd := &cobra.Command{
		Use:   "decrypt FILE.age|DIRECTORY",
		Short: "Decrypt secrets tracked by agec",
		Example: `  # By default, agec will try with key found in '~/.ssh/*'
  agec decrypt secret.txt.age
  
  # Specify identity file to decrypt
  agec decrypt secret.txt.age -i ~/.ssh/id_rsa

  # or pass private key to stdin
  cat ~/.ssh/id_rsa | agec decrypt secret.txt.age -i -
  
  # or set env AGEC_IDENTITY
  AGEC_IDENTITY=~/.ssh/id_rsa agec decrypt secret.txt.age
  
  # decrypt all in current directory
  agec decrypt .

  # decrypt tracked secrets under a specific directory
  agec decrypt config/prod/`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if ctx == nil {
				return ErrConfigurationNotFound
			}
			return runDecrypt(opts, args[0])
		},
		ValidArgsFunction: cobra.FixedCompletions([]string{"age"}, cobra.ShellCompDirectiveFilterFileExt),
	}

	f := cmd.Flags()
	f.StringVarP(&opts.IdentityFile, "identity", "i", os.Getenv("AGEC_IDENTITY"), "Specify identity file to decrypt file")
	f.BoolVarP(&opts.Force, "force", "f", false, "Overwrite the existing local plaintext")

	return cmd
}

func (opts *decryptOpt) loadIdentities() error {
	if opts.IdentityFile == "" {
		homedir, err := os.UserHomeDir()
		if err != nil {
			return err
		}

		sshdir := filepath.Join(homedir, ".ssh")

		keyfiles, err := os.ReadDir(sshdir)
		if err != nil {
			return err
		}

		for _, keyfile := range keyfiles {
			if keyfile.IsDir() {
				continue
			}
			ident, err := parseIdentitiesFile(filepath.Join(sshdir, keyfile.Name()))
			if err != nil {
				// TODO: debug log
				continue
			}
			opts.Identities = append(opts.Identities, ident...)
		}

		if len(opts.Identities) == 0 {
			return errors.New("failed to load identities from ~/.ssh, specify identity file")
		}

	} else {
		ident, err := parseIdentitiesFile(opts.IdentityFile)
		if err != nil {
			return err
		}
		opts.Identities = append(opts.Identities, ident...)
	}

	return nil
}

// https://github.com/FiloSottile/age/blob/cff70cffe2f665ef67cf243daafb064f0feb61a9/cmd/age/parse.go#L126
func parseIdentitiesFile(name string) ([]age.Identity, error) {
	var f *os.File
	if name == "-" {
		f = os.Stdin
	} else {
		var err error
		f, err = os.Open(name)
		if err != nil {
			return nil, fmt.Errorf("failed to open file: %v", err)
		}
		defer f.Close()
	}

	b := bufio.NewReader(f)
	p, _ := b.Peek(14) // length of "age-encryption" and "-----BEGIN AGE"
	peeked := string(p)

	switch {
	case strings.HasPrefix(peeked, "-----BEGIN"):
		const privateKeySizeLimit = 1 << 14 // 16 KiB
		contents, err := io.ReadAll(io.LimitReader(b, privateKeySizeLimit))
		if err != nil {
			return nil, fmt.Errorf("failed to read %q: %v", name, err)
		}
		if len(contents) == privateKeySizeLimit {
			return nil, fmt.Errorf("failed to read %q: file too long", name)
		}
		return parseSSHIdentity(name, contents)

	// An unencrypted age identity file.
	default:
		ids, err := age.ParseIdentities(b)
		if err != nil {
			return nil, fmt.Errorf("failed to read %q: %v", name, err)
		}
		return ids, nil
	}
}

func parseSSHIdentity(name string, pemBytes []byte) ([]age.Identity, error) {
	id, err := agessh.ParseIdentity(pemBytes)
	if err != nil {
		return nil, fmt.Errorf("malformed SSH identity in %q: %v", name, err)
	}

	return []age.Identity{id}, nil
}
