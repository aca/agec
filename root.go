package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"github.com/spf13/cobra"
)

func cmdMain() error {
	ctx, configErr := initContext()
	rootCmd := newRootCmd(ctx, os.Args[1:])

	var unlock func()
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	rootCmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		if cmd.Name() == "decrypt" {
			// Decryption locks each linked project separately.
			return nil
		}
		if configErr != nil && !errors.Is(configErr, os.ErrNotExist) && !errors.Is(configErr, ErrConfigurationNotFound) {
			return configErr
		}
		switch cmd.Name() {
		case "encrypt", "chown", "rm", "groupadd", "groupmod", "groupdel", "useradd", "usermod", "userdel":
		default:
			return nil
		}
		if ctx == nil {
			return nil
		}
		if err := ctx.locateStore(); err != nil {
			if cmd.Name() == "encrypt" {
				return err
			}
			return nil
		}
		var err error
		unlock, err = ctx.lockConfig()
		return err
	}
	return rootCmd.Execute()
}

func newRootCmd(ctx *Context, args []string) *cobra.Command {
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

	return cmd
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
