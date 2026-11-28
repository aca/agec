# agec

**age** en**c**rypt. Yet another attempt to store, manage and share secrets in git repository based on [age](https://github.com/FiloSottile/age).

## Background

There's plenty of mature solutions for this, [sops](https://github.com/mozilla/sops), [git-crypt](https://github.com/AGWA/git-crypt), [blackbox](https://github.com/StackExchange/blackbox), [agebox](https://github.com/slok/agebox), [git-agecrypt](https://github.com/vlaci/git-agecrypt).
I was frustrated with the way it all worked. I wanted something with

- Simple workflow, simple encryption with just SSH keys
- Better shell experience
  - Shell completions (bash, zsh, fish)
  - Invoke command from any subdirectory
- Mechanism to share secrets to limited users/groups in repository.

agec is basically just a small wrapper around [age](https://github.com/FiloSottile/age).

## Installation

Download binary from [releases](https://github.com/aca/agec/releases)

Linux
```
curl -L -o agec "https://github.com/aca/agec/releases/download/v0.2.0/agec_0.2.0_linux_amd64"
chmod +x ./agec
sudo mv ./agec /usr/local/bin
```

Darwin
```
curl -L -o agec "https://github.com/aca/agec/releases/download/v0.2.0/agec_0.2.0_darwin_all"
chmod +x ./agec
sudo mv ./agec /usr/local/bin
```

Building from source requires Go 1.26 or newer.
```
go install github.com/aca/agec@main
```

Shell completions require additional setup, supports bash/zsh/fish
```
agec completion [SHELL] --help
```

## Example workflow
Change "aca" with your github id. This example will use public keys registered in github for encryption.

Setup test directory
```
mkdir testdir && cd testdir && git init && agec init && echo "secret txt" > secret.txt
```

Add group "admin" and register "aca" and yourself as a member of group `admin`, with public keys from github
```
agec groupadd admin
curl "https://github.com/aca.keys" | agec useradd aca -g admin -R -
curl "https://github.com/{{ your github id }}.keys" | agec useradd {{ your github id }} -g admin -R -
```

Agec have concept of 'user', 'group'. You can check it in root configuration.
```
cat .agec.yaml
```

Create encrypted file that can be decrypted by members of group `admin`
```
agec encrypt secret.txt -g admin
```

decrypt file, it will try to decrypt file with keys in ~/.ssh by default.
```
agec decrypt secret.txt.age
```

edit files

chown updates owner of the secret, this will change owner of secret.txt from "group:admin" to "user:aca"
```
agec chown -u aca -g '' secret.txt
```

Re-encrypt it, but you won't be able to decrypt the secret as you are not the owner of secret anymore.
```
agec encrypt secret.txt
agec decrypt --force secret.txt.age # requires a current recipient identity
```

List of available commands, and detailed usage.
```
agec --help
agec [command] --help
```

## Local plaintext and Git

Commit the encrypted `.age` file, its symlink, and `.agec.yaml`. The symlink lets applications open the secret at its usual path. Each checkout stores its own plaintext under its Git directory in `agec/objects`. The local `.agec/store` link resolves that directory in ordinary clones and linked worktrees. agec creates the local link and its Git ignore rule automatically. A successful encrypt or decrypt converts an older tracked link to the portable format.

After cloning or adding a worktree, run `agec decrypt FILE.age` to populate an empty cache. Pass a directory to decrypt the secrets registered below it, including nested directories. For example, `agec decrypt config/prod/` selects the production subtree and `agec decrypt .` selects the current subtree. A directory run skips already decrypted files and entries with filesystem permission errors. It reports other failures after processing the remaining files. Use `--force` to replace existing local edits. Cache directories use mode `0700` and plaintext files use `0600`. A filesystem backup that includes the Git directory can include plaintext.

Decryption follows file and directory symlinks at any depth. It visits each physical directory once and checks each linked ciphertext against the target project’s `.agec.yaml`. For example, if `x/config` points to another checkout’s `prod` directory, `agec decrypt ./x` decrypts the registered files in `prod`, and the plaintext is accessible through `x/config`.

Within one project, a file link such as `2/xxx.age` pointing to `../1/xxx.age` keeps its own plaintext at `2/xxx`. A file link with another extension or pointing into a different project decrypts at the registered target’s plaintext path. Relative identity paths are resolved from the caller’s working directory.

## Recipient changes

The configuration exposes file paths, group memberships, and recipient public keys to repository readers. Review changes to recipients along with the ciphertext. When an agec command changes a file's effective recipient keys, it lists the affected file and records `needs_reencrypt: true` in the configuration. Run `agec encrypt FILE` for each listed file, then commit the updated configuration and ciphertext together. If you edited the policy YAML by hand, use `agec encrypt --force FILE`.

Earlier commits and previously decrypted copies remain accessible to their original recipients. Rotate the underlying credential when removing someone's access to a live service.
