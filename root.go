package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"github.com/rogpeppe/go-internal/lockedfile"
	"github.com/spf13/cobra"
)

func cmdMain() error {
	ctx, err := initContext()
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, ErrConfigurationNotFound) {
			return err
		}
	}

	rootCmd, err := newRootCmd(ctx, os.Stdout, os.Args[1:])
	if err != nil {
		return err
	}

	var unlock func()
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	rootCmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		switch cmd.Name() {
		case "encrypt", "decrypt", "chown", "rm", "groupadd", "groupmod", "groupdel", "useradd", "usermod", "userdel":
		default:
			return nil
		}
		if ctx == nil {
			return nil
		}
		if err := ctx.locateStore(); err != nil {
			if cmd.Name() == "encrypt" || cmd.Name() == "decrypt" {
				return err
			}
			return nil
		}
		// Serialize policy changes with the ciphertext and cache updates they govern.
		unlock, err = lockedfile.MutexAt(filepath.Join(ctx.GitDir, "agec.lock")).Lock()
		if err != nil {
			return err
		}
		return ctx.readConfig()
	}
	return rootCmd.Execute()
}

func newRootCmd(ctx *Context, out io.Writer, args []string) (*cobra.Command, error) {
	versionFlag := false
	cmd := &cobra.Command{
		Use:           "agec",
		SilenceUsage:  true,
		SilenceErrors: true,
		Run: func(cmd *cobra.Command, args []string) {
			if versionFlag {
				fmt.Println(version)
			} else {
				cmd.Help()
			}
		},
	}

	f := cmd.PersistentFlags()
	f.BoolP("verbose", "v", false, "verbose output for debugging purposes")
	f.BoolVar(&versionFlag, "version", false, "print version")
	cmd.SetArgs(args)

	cmd.AddCommand(
		newInitCmd(ctx),
		newLsCmd(ctx),
		newRmCmd(ctx),

		newEncryptCmd(ctx),
		newDecryptCmd(ctx),

		newUserAddCmd(ctx),
		newUserModCmd(ctx),
		newUserDelCmd(ctx),

		newGroupAddCmd(ctx),
		newGroupModCmd(ctx),
		newGroupDelCmd(ctx),

		newChownCmd(ctx),

		newGroupsCmd(ctx),
	)

	return cmd, nil
}

func parseRecipient(arg string) (age.Recipient, error) {
	switch {
	case strings.HasPrefix(arg, "age1"):
		return age.ParseX25519Recipient(arg)
	case strings.HasPrefix(arg, "ssh-"):
		return agessh.ParseRecipient(arg)
	}
	return nil, fmt.Errorf("unknown recipient type: %q", arg)
}

func ParseRecipients(r io.Reader) ([]age.Recipient, error) {
	scanner := bufio.NewScanner(r)

	var recs []age.Recipient

	var n int
	for scanner.Scan() {
		n++
		line := scanner.Text()
		if strings.HasPrefix(line, "#") || line == "" {
			continue
		}
		r, err := parseRecipient(line)
		if err != nil {
			return nil, fmt.Errorf("malformed recipient at line %d", n)
		}
		recs = append(recs, r)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("failed to read recipients file: %v", err)
	}
	if len(recs) == 0 {
		return nil, fmt.Errorf("no recipients found")
	}
	return recs, nil
}
