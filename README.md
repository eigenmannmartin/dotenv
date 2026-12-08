# dotenv

Personal, portable, devcontainer-aware dotfiles, managed with
[chezmoi](https://www.chezmoi.io/). (The name predates the `.env`/dotenv
tooling collision — this is a *dotfiles* repo, not env-var loading.)

## Bootstrap

A new machine (or a container with `git`):

```sh
sh -c "$(curl -fsLS https://get.chezmoi.io)" -- -b "$HOME/.local/bin" \
  init --apply https://github.com/eigenmannmartin/dotenv.git
```

Two details that matter on a *fresh* box: `-b ~/.local/bin` puts chezmoi somewhere
permanent and on `PATH` (the installer otherwise drops it in `./bin`, so the later
bare `chezmoi apply` would be "command not found" on Linux, where nothing else
installs chezmoi), and the **https** remote works before any SSH key exists — switch
the remote to SSH afterwards if you want to push.

…or from a local clone:

```sh
./install.sh
```

chezmoi reads [`.chezmoiroot`](.chezmoiroot) and treats [`home/`](home) as the
source state (`dot_zshrc` → `~/.zshrc`, etc.). Repo-meta files at the root
(`README.md`, `install.sh`, `.devcontainer/`, `git/`) are *not* applied to
`$HOME`.

## Feature profiles

A throwaway VM shouldn't wait for a toolchain it will never use, so installs are
split into groups. `core` alone — the default — is just the shell:

```sh
./install.sh                                  # core: zsh, tmux, prompt, atuin, fzf…
DOTENV_FEATURES=core,devlite ./install.sh     # + neovim/LazyVim, lazygit, node, jq
DOTENV_FEATURES=core,dev ./install.sh         # + containers (OrbStack on macOS)
DOTENV_FEATURES=core,dev,k8s,vpn ./install.sh # everything
```

| Feature | Adds |
|---|---|
| `core` | zsh + plugins, tmux + tpm, terminfo, oh-my-posh, atuin, fzf/ripgrep/bat/eza/zoxide/delta/fd |
| `devlite` | neovim + LazyVim config, lazygit, node, jq, direnv, btop, devcontainer CLI + `dx`, git-lfs, pnpm, prettier (macOS also yq, gh + gh-dash, mise, git-absorb, dust/duf/procs) |
| `dev` | **`devlite` + the container layer**: OrbStack (macOS only) and lazydocker/dive (+ ctop on macOS) |
| `k8s` | k9s + its config, [sofka](https://github.com/nklmilojevic/sofka), helm, helmfmt; kubectl on Linux (macOS also kubectx/stern/kubecolor) |
| `vpn` | openconnect + openconnect-saml → the [`cisco-vpn`](#cisco-vpn-entra-id-sso-from-the-lima-vm) command |
| `ai` | Claude Code + Codex CLIs (`claude`, `codex`) + [Backlog.md](#backlogmd-boards) (`backlog`), via npm — implies `devlite` for node |
| `docker` | docker engine + compose, so [devcontainers](#dev-containers) run in the VM itself |
| `op` | the 1Password CLI up front, for [`secrets`](#secrets-into-env-vars-and-logins) and direnv's `use_op` — without it `secrets` installs it on first use |
| `flutter` | fvm + CocoaPods for Flutter/iOS work — macOS only; the Flutter SDK itself is per-project (`fvm install` reads `.fvmrc`), Xcode from the App Store |

`dev` is `devlite` plus everything container-shaped, split out because that half is the
expensive one — OrbStack is a ~1 GB cask with a VM behind it, and a box you only edit
code on never needs it. **OrbStack is macOS-only**: on Linux `dev` installs just the
clients (lazydocker, dive), and the engine they talk to comes from `docker` (apt
`docker.io`) or a remote `DOCKER_HOST`. Asking for `dev` always brings `devlite` with
it, so `core,dev` and `core,devlite,dev` are the same machine.

The choice is frozen into `~/.config/chezmoi/chezmoi.toml` by
[`home/.chezmoi.toml.tmpl`](home/.chezmoi.toml.tmpl), so later bare `chezmoi apply`
runs keep it; re-run `install.sh` with a new `DOTENV_FEATURES` to change it. An
unknown feature name aborts `init` rather than quietly installing less than asked.
Machines that predate this split (config with a `sourceDir` and no `[data]`) keep
getting **everything**, so upgrading can't silently strip a working workstation —
run `DOTENV_FEATURES=core,devlite ./install.sh` there once to opt into a smaller set. Gating
happens in two places: [`.chezmoiignore`](home/.chezmoiignore) keeps unused *configs*
from deploying at all (a core-only box never gets `~/.config/nvim`, so LazyVim never
bootstraps), and the
[package script](home/.chezmoiscripts/run_onchange_after_20-install-packages.sh.tmpl)
skips the matching installs. On macOS the same split applies via
[`Brewfile`](Brewfile) + [`Brewfile.devlite`](Brewfile.devlite) +
[`Brewfile.dev`](Brewfile.dev) + [`Brewfile.k8s`](Brewfile.k8s) +
[`Brewfile.flutter`](Brewfile.flutter); the per-feature files
are additive, so `Brewfile.dev` holds only what `dev` adds on top of `devlite`.

## The tools: one Go binary

`vm`, `dx`, `secrets`, `git-signing`, `dotenv-persist` and `dotenv-maint` are one
program, [`cli/`](cli) — a Go binary installed as `~/.local/bin/dotenv-tools`, with
those six names symlinked to it by chezmoi (it picks the command from the name it was
started under; `dotenv-tools vm …` works too). They used to be six bash scripts; as
one program they share their helpers, have unit tests (`go test ./cli`), and no longer
have to stay inside what macOS's bash 3.2 can do. [`cisco-vpn`](#cisco-vpn-entra-id-sso-from-the-lima-vm)
is still a script: it is mostly a conversation with openconnect and systemd.

[`run_onchange_after_10-install-cli`](home/.chezmoiscripts/run_onchange_after_10-install-cli.sh.tmpl)
installs it on every `chezmoi apply` that brings new CLI source: built from the
checkout when Go ≥ 1.21 is on the box, otherwise downloaded from the rolling
[`cli-latest`](https://github.com/eigenmannmartin/dotenv/releases/tag/cli-latest)
release that [CI](.github/workflows/cli.yml) publishes from `main` (macOS and Linux,
arm64 and amd64). To work on it: edit `cli/*.go`, `go test ./cli`, then
`go build -o ~/.local/bin/dotenv-tools ./cli`.

## Lima VMs

[`vm`](cli/vm.go) builds purpose-specific Lima VMs on the
Mac, each bootstrapping this repo with the right feature set (Lima itself comes from
the core [`Brewfile`](Brewfile)):

```sh
vm new scratch                          # core only — fastest build
vm new work --profile devlite           # neovim/node/lazygit, no container layer
vm new hsg  --profile vpn               # the one that needs corporate VPN access
vm new lab  --profile k8s --profile vpn # profiles COMBINE (same as --profile k8s,vpn)
vm new big  --profile full --cpus 8 --memory 16 --disk 120 --autostart
vm new box  --profile ai                # + claude code & codex CLIs — an ISOLATED box
vm new box  --profile docker            # + a docker engine, for devcontainers in the VM
vm ls | vm shell <name> | vm ssh <name> | vm start|stop|rm <name>

vm resize work --cpus 8 --memory 16     # change an existing VM (disk can only grow)
vm rebuild work                         # delete + recreate with the options it was made with
vm autostart work [on|off]              # start it when you log in to the Mac
vm update --all [--system] [--clean]    # dotfiles (+ apt upgrade, + free disk) in every VM
vm doctor                               # disk, pending updates, restart-needed, logins, signing
```

### Sizing

Lima's default is 4 cpus / 4 GiB / 100 GiB for everything — too much for a shell-only
scratch box, too little for one running an agent next to a toolchain. So the size
follows the profile: every feature has a row, and a VM gets the largest value in each
column across the features it has.

| Feature | cpus | memory | disk |
|---|---|---|---|
| `core`, `op` | 2 | 2 GiB | 20 GiB |
| `devlite`, `vpn` | 2 | 4 GiB | 30 GiB |
| `dev`, `k8s` | 2 | 4 GiB | 40 GiB |
| `ai` | 4 | 8 GiB | 60 GiB |
| `docker` | 4 | 8 GiB | 80 GiB |

`--cpus` / `--memory` / `--disk` win over the table. Table values are capped to the
Mac — never more cores than it has, never more than half its RAM. The disk is sparse,
so its size is a ceiling rather than an allocation, but it can never shrink — which is
why the defaults start small.

`vm resize` stops the instance if it is running, edits its config, and starts it again
— Lima only lets cpus/memory/disk change while the VM is down, and it has no way to
*shrink* a disk, so asking for less than it has is an error.

### Autostart, rebuild, maintenance

- **`vm autostart <name>`** (or `vm new … --autostart`) registers the VM to start when
  you log in to the Mac — `limactl autostart` on Lima ≥ 2.2, `start-at-login` before.
  Pair it with [`vm proxy autostart`](#browse-through-a-vms-vpn) for a VPN box that is
  simply there after a reboot.
- **`vm rebuild <name>`** deletes the VM and recreates it with exactly the options it
  was created with (`vm new` records them in `~/.config/dotenv/vms/<name>` — flags
  only, never a secret). Options given to `rebuild` are appended, so
  `vm rebuild work --memory 12` changes one thing and keeps the rest. What survives is
  what was designed to: the login store and anything on a `--mount`. It asks first;
  `-y` skips that. VMs created before this existed have no record and say so.
- **`vm update [name…|--all]`** pulls the dotfiles and applies them in each running VM
  — which also installs whatever a feature gained since the box was built.
  `--system` adds an apt upgrade, `--clean` frees disk (apt caches, old journals,
  dangling docker layers, then `fstrim` so the sparse disk file on the Mac actually
  gives the space back). It is [`dotenv-maint`](cli/maint.go)
  in the guest, usable there directly. Security updates need none of this: Ubuntu's
  cloud images run unattended-upgrades on their own.
- **`vm doctor`** prints a few lines per running VM: dotfiles revision and how far
  behind, disk, upgradable packages, whether a restart is pending, which login store
  it uses, whether an SSH agent is forwarded, and whether signing is on.

`--profile` and `--features` may each be repeated and/or comma-separated; everything
unions together, de-duplicates, and is emitted in a fixed order, so `k8s vpn` and
`vpn k8s` build the identical VM. An unknown profile or feature aborts before any VM
is created.

It drives [`~/.lima/_templates/dotenv.yaml`](home/dot_lima/_templates/dotenv.yaml)
(`$LIMA_HOME/_templates` is searched first, so it resolves as `template://dotenv`),
passing the profile as a Lima `param`. The VM clones this repo on first boot and
runs `install.sh` with the matching `DOTENV_FEATURES`. A readiness probe is what
makes a failed bootstrap actually fail `vm new` — a failing Lima provision script
otherwise only logs a warning and leaves you with a half-built VM.

### Mounts — your home directory is not shared

```sh
vm new work --mount ~/code --mount ~/notes:ro   # writable unless you say :ro
vm new work --no-mounts                         # not even the defaults
printf '~/code\n~/notes:ro\n' > ~/.config/dotenv/vm-mounts   # the ones you always want
```

The template bases on `template://_images/ubuntu`, **not** `template://ubuntu` —
the latter pulls in `_default/mounts`, which shares all of `~`. That is the only way
to opt out: a child template cannot unset an inherited mount (`mounts: []` merges to
no effect), and `limactl --mount-none` is rejected when combined with `--mount`, so
it cannot be undone from the CLI either.

Two consequences worth knowing: `limactl shell` can no longer land you in the host
cwd unless that directory happens to be mounted (it warns and drops you in `$HOME`),
and **existing VMs keep the mounts they were created with** — only new ones are
affected.

### Browse through a VM's VPN

```sh
vm proxy hsg          # SOCKS5 on 127.0.0.1:1080, in the background
vm proxy lab 9090     # a second one, different port
vm proxy status       # which are up, on which ports
vm proxy stop [name]  # stop one, or all of them
vm proxy ensure hsg   # (re)start only if it's gone — safe to run any time
vm proxy open hsg [url]      # …and a Chrome window that uses it
vm proxy autostart hsg       # keep it up: at login, re-checked every minute
vm proxy autostart off hsg
vm proxy hsg --foreground
```

`vm proxy open` is the two steps you would otherwise type: make sure the proxy is up,
then open Chrome through it with a profile of its own — kept under
`~/.local/state/dotenv/chrome-<name>`, so intranet logins survive between sessions and
only that window rides the VPN.

`vm proxy autostart` installs a LaunchAgent that runs `vm proxy ensure` at login and
once a minute after. The interval is the half that matters: `ensure` is a no-op while
the proxy is alive and replaces it once it is dead, so the after-sleep case below
fixes itself before you notice. While the VM is stopped it does nothing, silently.

An SSH dynamic forward into the VM. With SOCKS5 the browser hands over the *hostname*
rather than an address, so DNS resolves inside the VM too — which is what makes
split-horizon intranet names work while the rest of the Mac stays off the VPN.

Backgrounding uses ssh's own **ControlMaster** rather than a pid file: `-M` leaves a
control socket in `~/.local/state/dotenv/`, and `-O check` / `-O exit` then query and
stop that exact connection. Nothing to go stale, and no chance of signalling an
unrelated ssh. `status` cleans up sockets whose ssh has died (the file outlives it).

**When intranet pages stop loading**, one of two links is down, and each now looks
after itself. A Mac sleep tends to leave the ssh master *wedged* — socket present,
nothing flowing — so the proxy runs with `ServerAliveInterval=15` /
`ServerAliveCountMax=4`: a wedged master turns into a dead one within a minute, and
`vm proxy ensure hsg` (idempotent, reuses the previous port) puts it back. If the
proxy is up but VPN targets are still unreachable, the tunnel *inside* the VM is
what's wedged — the VM-side watchdog heals that on its own within a couple of
minutes (see [running it as a service](#running-it-as-a-service)), or immediately
with `vm shell hsg cisco-vpn heal`.

## Logins that survive a rebuild

`vm new` mounts one small host directory and
[`dotenv-persist`](cli/persist.go) symlinks the
credential files into it. **Which** directory is the `--logins` choice:

| `--logins` | Store | Who sees it |
|---|---|---|
| `shared` (default) | `~/.local/share/dotenv/vm-logins` | every shared-login VM — log in once, on any of them |
| `own` (default with `ai`) | `~/.local/share/dotenv/vm-logins.d/<name>` | that VM alone; survives *its* rebuild |
| `none` | — | nothing leaves the VM (`--persist DIR` picks an explicit path instead) |

### Agent VMs do not share your logins

A VM with the `ai` feature is **isolated by default**, in two ways:

- **Its own login store.** The `gh` token and the 1Password service-account token an
  agent can read are the ones you put in *that* box — so give each a token of its own
  (a fine-grained GitHub token limited to the repos it works on; a service account
  scoped to one vault). Revoking one box touches nothing else, and no agent ever holds
  the credentials your VPN or k8s VM uses. The store is a sibling of the shared one,
  not a subdirectory: the mount is the boundary.
- **No forwarded SSH agent.** Forwarding hands the guest every key in the Mac's
  1Password agent — push to anything you can push to, sign as you. An isolated VM
  instead gets [a signing key of its own](#git-signing-and-auth) and pushes over HTTPS
  with its own token.

`--logins shared` and `--forward-agent` opt back in, one at a time. This applies to
VMs created from now on: an existing `ai` VM keeps the shared store and the forwarded
agent it was built with until you recreate it.

```sh
dotenv-persist            # link everything (runs automatically on every chezmoi apply)
dotenv-persist status     # shared / local / not created yet
dotenv-persist add .aws/credentials
dotenv-persist unshare .config/op   # reverse it; the real file goes back to $HOME
```

Kept in the store by default: atuin's `key` + `session`, `gh/hosts.yml`, your git
identity (`~/.config/git/identity` — see below), the 1Password service-account token,
the runai/argocd logins, and `~/.ssh/id_ed25519_vm` — the per-VM signing key, which
only exists on a box with no forwarded agent.

Deliberately **not** shared, and worth knowing why:

- atuin's `history.db` — SQLite over a virtiofs/sshfs mount risks corruption, and it
  doesn't need sharing, since the key and session are what let `atuin sync` pull the
  same history into every VM.
- `~/.config/op` — the 1Password CLI **refuses to run** when its config directory is
  a symlink, and it has a `--config` flag but no environment variable, so there is no
  way to redirect it for every invocation. It also buys nothing: with a service
  account the token *is* the credential, and `secrets` reads that file itself.
- Claude Code — login (`.claude/.credentials.json`), `.claude.json` and the session
  transcripts (`.claude/projects/`) are **per VM**: log in once in each box. A shared
  OAuth refresh token is rotated by whichever VM refreshes first, which silently logs
  every other VM out, and concurrent sessions on different VMs fight over one
  `.claude.json`. These used to be shared; `dotenv-persist` now removes any leftover
  link to the store on its own, and the old copies in the store can be deleted on the
  host.

That second one generalises — share credential **files**, not config **directories**,
and check that the tool tolerates a symlink before adding one.

**git identity.** A fresh VM used to fail its first commit with *"Author identity
unknown"*, and a `git config --global user.email` set to fix it lasted exactly until
the next `vm rm`. So `vm new` copies the host's `user.name`/`user.email` into
`~/.config/git/identity` in the store (once — after that the file is yours), the
installer adds an `include.path` for it to `~/.gitconfig`, and dotenv-persist links it
into every VM. Included rather than copied, so editing that one file changes every box.
Only the identity, not the whole `~/.gitconfig`: that file points commit signing at
`/Applications/1Password.app`, which does not exist in a Linux guest.

`~/.zshrc` re-runs it (quietly, in the background) on every shell start, and you can
re-run it by hand any time. That matters because atuin and `gh` replace
a credential by `rename()`, which swaps out the symlink for a real file — after which
the token they just refreshed lives in this VM alone and `vm rm` takes it with it.
Re-running re-captures whatever came unlinked — newer file wins, and the one that
loses is kept as `.dotenv-bak` rather than deleted. Waiting to be told to re-run was
never going to work: the rewrite happens silently, long after any login.

## Git signing and auth

[`git-signing`](cli/signing.go) wires SSH commit signing
and GitHub auth for wherever it runs. `vm new` runs it for you at the end of a build;
by hand it is:

```sh
git-signing setup                 # pick the mode for this box and wire it
git-signing setup --agent work    # sign with the agent key whose name matches "work"
git-signing setup --local         # sign with a key that lives on this box
git-signing auth [--ssh|--https]  # only the push/pull half
git-signing status
```

| Where | Signs with | Pushes with |
|---|---|---|
| Mac | the 1Password key, via `op-ssh-sign` | SSH, the 1Password agent |
| VM with the forwarded agent | the same key, through the agent — approval popup on the Mac, no key in the guest | SSH, through the agent |
| isolated VM (`ai`) | its **own** key, `~/.ssh/id_ed25519_vm` | HTTPS with its **own** `gh` token |
| devcontainer | whatever the box around it uses — via a socket, never a key | the same; token per command |

For the isolated case, `setup` generates the key, prints the public half, and tells you
the one thing left to do — register it on GitHub as a **signing** key
(`gh ssh-key add ~/.ssh/id_ed25519_vm.pub --type signing`) so its commits show as
Verified. It lives in the VM's login store, so `vm rebuild` comes back with the same
key and GitHub needs telling once. Commits from that box are then attributable to it,
and revoking the key affects nothing else.

Auth there is `gh`'s credential helper plus an `insteadOf` rewrite of
`git@github.com:` remotes to HTTPS, so existing SSH-style clones work unedited; log
the box in with `gh auth login` or `secrets login gh`. The rewrite is also how the
mode is recorded — `git-signing auth --ssh` removes exactly those two entries and
nothing else of yours.

With an agent, `setup` picks the key whose name matches `$DOTENV_SIGNING_KEY`
(default `github` — the 1Password item title), or the only key if there is one. It
never touches a box that already has `user.signingkey` unless told `--force`, so
running it on the Mac is safe. [`git/1password-signing.gitconfig`](git/1password-signing.gitconfig)
remains as the include-file alternative for the Mac.

## What's managed today

| Target | Notes |
|---|---|
| `~/.zshrc` | 1Password SSH-agent wiring (guarded), **opt-in tmux auto-start** (`TMUX_AUTOSTART=1`; off by default, skipped in tmux/VS Code/devcontainers/CI), **modern CLI aliases** (eza/bat) + plugins (autosuggestions, fast-syntax-highlighting, zoxide, fzf-tab), **Esc-Esc → sudo** |
| `~/.zshenv` | `PATH` for **non-interactive** shells — read by every zsh, so `ssh vm claude` finds `~/.local/bin` |
| `~/.zprofile` | guarded Homebrew + rbenv init, + the same PATH for login shells |
| `~/.tmux.conf` | `C-a` prefix, vim nav, **Catppuccin v2** block status line (host·ip·session), **popups** (M-f sessionizer, prefix+g lazygit, prefix+Tab extrakto), resurrect/continuum (periodic save, manual restore via `prefix+C-r`, no auto-restore), **nested-session F12 toggle + remote tint** |
| `~/.config/kitty/kitty.conf` | **opaque** (`background_opacity 1.0`), FiraCode Nerd Font, `macos_option_as_alt right` (left Option types `@{}[]`), square tabs, no cursor-trail — **host-only** |
| `~/.config/kitty/current-theme.conf` | Catppuccin-Macchiato palette (generated by `kitten themes`) — **host-only** |
| `~/.config/oh-my-posh/config.omp.json` | Catppuccin prompt: per-project **color bar**, **git status**, **transient** + **right-prompt**, **kube-context guard** |
| `~/.config/nvim` | **LazyVim** + Catppuccin Macchiato + **lang extras** (Go/Py/Docker/k8s/Helm/Dart + DAP); `lazy-lock` pinned |
| `~/.config/atuin/config.toml` | atuin shell history — **synced to the home-network server** (set `sync_address`) |
| `~/.config/{k9s,sofka,lazygit,gh-dash,direnv}` | k9s (blue skin + full logs), sofka (Macchiato skin), lazygit & gh-dash themes, direnv `use_op` secrets helper |
| `~/.config/git/ignore` | global gitignore (git reads it with no config) — currently `.backlog/` |
| `~/.config/dotenv/secrets.env` | `op://` references for [`secrets`](#secrets-into-env-vars-and-logins) — **created once, never overwritten** |
| `~/.local/bin/dotenv-tools` | [the Go binary](#the-tools-one-go-binary) behind `vm`, `dx`, `secrets`, `git-signing`, `dotenv-persist`, `dotenv-maint` (each a symlink to it) |
| `~/.lima/_templates/dotenv.yaml` + `~/.local/bin/vm` | [Lima VMs](#lima-vms) — **host-only** |

## Per-project prompt badge

Folders under `~/code` get a colored badge at the start of the prompt so you
always know which project you're in (e.g. `hsg` = green, `bechterew` = blue).
Colors are pinned in `~/.zshrc` via `DOTENV_PROJECT_COLOR_MAP`; any other project
gets a stable auto-assigned color from the Catppuccin palette. A `chpwd` hook
exports `DOTENV_PROJECT` / `DOTENV_PROJECT_COLOR`, which the oh-my-posh segment
reads — so it updates instantly on `cd`, is correct per pane, and shows nothing
outside `~/code`. Pin a new project by adding a line to the map.

## Terminal tools (cheat-sheet)

Modern replacements for everyday commands — aliased in `~/.zshrc`, each guarded
so a barebones container falls back to the original command:

| Command | What it does |
|---|---|
| `ls` / `ll` / `la` | [`eza`](https://eza.rocks) — `ls` with icons, colors and git status |
| `lt` | `eza` 2-level directory tree |
| `cat` | [`bat`](https://github.com/sharkdp/bat) — `cat` with syntax highlighting (Catppuccin Macchiato; plain when piped) |

**Shell amenities** (zsh, all guarded — no-op if the tool is missing):

| Key / command | What it does |
|---|---|
| _start typing_ | greyed **autosuggestion** from history (`→` accepts) via [zsh-autosuggestions](https://github.com/zsh-users/zsh-autosuggestions), plus live **syntax highlighting** via [fast-syntax-highlighting](https://github.com/zdharma-continuum/fast-syntax-highlighting) |
| `z <dir>` / `zi` | [zoxide](https://github.com/ajeetdsouza/zoxide) — smart `cd` by frecency / interactive fuzzy pick |
| `Ctrl-T` / `Alt-C` / `Tab` | fzf (**Catppuccin-themed, bat/eza previews**): insert a file / `cd` into a subdir / fuzzy completion menu (`Ctrl-R` stays [atuin]) |
| `Esc` `Esc` | toggle a leading `sudo` (on an empty line, prefixes the previous command) |
| `git diff` / `log` / `show` | [delta](https://dandavison.github.io/delta) — syntax-highlighted, line-numbered diffs (Catppuccin) |
| `man <cmd>` | colored man pages (rendered through bat) |
| `cd <repo>` | [direnv](https://direnv.net) + 1Password: a repo's `.envrc` loads `op://` secrets on entry, unloads on leave — nothing secret on disk (`use_op` helper) |

[atuin]: https://atuin.sh

**tmux popups** (floating, dismiss on exit):

| Key | What it does |
|---|---|
| `M-f` | fzf **project switcher** — pick a `~/code` project; it becomes a tmux session (lights up the color bar) |
| `M-s` | **ssh + port-forward launcher** — fzf over `~/.ssh/config` hosts + saved forwards (`~/.config/ssh-launch/targets`, a local file); opens in a named window. Type an unlisted host to ssh ad-hoc. Also runnable as `ssh-launch`. |
| `prefix`+`g` / `cmd`+`g` | **lazygit** — stage hunks, rebase, stash (Catppuccin + delta; `cmd+g` is the kitty overlay) |
| `prefix`+`Tab` | **extrakto** — fuzzy-grab any path / SHA / pod-name / URL off the screen |

**Prompt** also gains a **transient prompt** (past lines collapse to a `❯`, red on failure), a **right-prompt** (`✓`/`✗` exit code, exec-time when >2s, clock), and a **kube-context guard** (`⎈ ctx:ns` — peach on a remote cluster, teal on local, hidden when none). **`ssh`** auto-uses `kitten ssh` inside kitty so terminfo/colors work on every remote.

Container & Kubernetes inspection — the **`dev`** feature (lazydocker/ctop/dive, via
[`Brewfile.dev`](Brewfile.dev)) and the **`k8s`** feature (the rest, via
[`Brewfile.k8s`](Brewfile.k8s)); `docker`, `docker compose` and `kubectl` themselves
come from OrbStack, which is macOS-only — in a Linux VM `dev` brings lazydocker and
dive only, and the engine comes from the `docker` feature:

| Command | What it does |
|---|---|
| `lazydocker` | TUI dashboard for Docker — containers, images, volumes, logs |
| `ctop` | top-like live CPU/mem/net per running container |
| `dive` | explore a Docker image layer by layer to find wasted space |
| `k9s` | full-screen TUI for Kubernetes — Catppuccin Macchiato skin (blue-accented), configured to show full logs |
| `kubectx` | switch between Kubernetes clusters/contexts by name |
| `kubens` | switch the active Kubernetes namespace |
| `stern` | tail & color-code logs from multiple pods at once |
| `helm` | install, upgrade & inspect apps packaged as Helm charts |
| `helmfmt` | format the Go-template side of a chart (`{{ if }}`/`range` indentation) without touching its YAML |

**More dev tooling** — the **`devlite`** feature ([`Brewfile.devlite`](Brewfile.devlite),
also pulled in by `dev`); on Linux only neovim/node/jq/direnv/btop/lazygit arrive, the
rest stay macOS-only:

| Command | What it does |
|---|---|
| `k` | [kubecolor](https://github.com/kubecolor/kubecolor) — colorized `kubectl` (blue) + completion |
| `jq` / `yq` | query & transform JSON / YAML (manifests, `-o json`, API output) |
| `mise` | per-project tool versions (Go/Python/Node/Dart) + tasks; auto-switches on `cd` |
| `gh` / `ghd` | GitHub CLI (PRs/issues/reviews) + `gh dash` TUI dashboard (Catppuccin) |
| `git absorb` | auto-route fixup commits into the right history, then autosquash |
| `gwt <branch>` | spin up a linked git **worktree** in a sibling dir (`gwt-rm` removes it) |
| `dust` / `duf` / `procs` | prettier `du` / `df` / `ps` |
| `btop` | system monitor (CPU/mem/net/processes) |
| `cisco-vpn` | Cisco AnyConnect VPN with **Entra ID SSO** from the headless VM — see [below](#cisco-vpn-entra-id-sso-from-the-lima-vm) |
| kitty `ctrl+shift+p>…` | hints: grab a path (`f`), file:line (`n`), git hash (`h`), or line (`l`) off the screen |

**atuin sync** — shell history syncs to a self-hosted server on the home network.
Set `sync_address` in [`atuin/config.toml`](home/dot_config/atuin/config.toml), then
`secrets login atuin` (see [1Password](#1password)) — or by hand,
`atuin login -u <user> -k <key>` + `atuin sync`. One history everywhere; the login
itself survives VM rebuilds via [`dotenv-persist`](#logins-that-survive-a-rebuild).

## Backlog.md boards

[Backlog.md](https://github.com/MrLesk/Backlog.md) keeps a project's tasks as markdown
in the repo, with a terminal kanban board and a web UI. It comes with the `ai` feature
(`npm i -g backlog.md`, prebuilt per-platform binaries, no node floor).

```sh
backlog init "my project"     # --no-git for a filesystem-only board
backlog task create "..."
backlog board                 # kanban in the terminal
backlog browser               # web UI on :6420
```

Three things worth setting on a VM, none of which `init` gets right for this setup:

```sh
backlog config set autoOpenBrowser false        # there is no browser in the VM to open
backlog completion install --shell zsh          # init installs BASH completions
echo 'backlog/' >> .git/info/exclude            # keep the board out of the repo
```

**`backlog browser` needs no port forwarding.** Lima forwards every guest loopback
listener to the Mac's `127.0.0.1`, so the board served inside the VM opens at
`http://localhost:6420` in the Mac's browser — the same mechanism the VPN SSO callback
rides on. Two VMs on the same port collide on the host; `defaultPort` in
`backlog/config.yml` (or `--port`) moves one. `autoOpenBrowser` is on by default and
has nothing to open in a headless guest, so turn it off and click the URL yourself.

Completions install to `~/.zsh/completions`, which is on no default `fpath` — the
[`.zshrc`](home/dot_zshrc) adds it, before `compinit`, or they would be written and
then silently ignored.

**Keeping it out of the repo.** Backlog.md stores tasks in a *project-relative* folder
(`backlog/` by default, config in `backlog/config.yml`), so it cannot be pointed
outside the working tree. `.git/info/exclude` is the right lever: per-repo, and unlike
a `.gitignore` line it is itself untracked, so nothing about the board reaches the
project's history. [`~/.config/git/ignore`](home/dot_config/git/ignore) covers the
`.backlog/` spelling globally for repos where you choose that name — deliberately
*not* plain `backlog/`, since globally ignoring that would hide legitimately-named
directories in unrelated repos (Backlog.md's own repo keeps its tasks in `backlog/`).

Note that a non-MCP `init` also writes an `AGENTS.md` at the repo root, which is a
tracked file in the project — exclude that too if you don't want it committed.

**Persisting it** depends on where the repo lives, and the good case needs nothing:

- **Repo on a `--mount`** (`vm new work --mount ~/code`): the folder is already on the
  Mac's disk and survives `vm rm` for free. This is the shape to prefer.
- **Repo cloned inside the VM**: it dies with the VM. `dotenv-persist project backlog`
  moves it into the [shared store](#logins-that-survive-a-rebuild) under
  `projects/<repo>/` and symlinks it back, so it survives rebuilds — and every VM on
  that store sees the same board.

## tmux inside tmux

Unavoidable here: a tmux on the Mac, `vm shell hsg`, and the VM's `.zshrc` starts its
own tmux. Two servers, one `C-a`, and the outer one eats every keystroke.

| Key | Goes to |
|---|---|
| `C-a <key>` | the **outer** session (the Mac's) |
| `C-a C-a <key>` | the **inner** session — sends one prefix through |
| `F12` | toggles the outer session **off entirely**; every key falls through until you press it again |

`C-a C-a` is right for a one-off (`C-a C-a c` opens a window inside). `F12` is for
when you're going to *work* in there: it unsets the outer prefix and swaps its key
table for an empty one, so even a bare `C-a` reaches the inner tmux. Whichever tmux is
outermost always wins `F12`, since it reads the terminal first — the key is never
ambiguous.

**The colour half**, because two identical status bars an inch apart are unreadable:

- While the outer session is **off**, its bar goes flat grey. That is the signal that
  your keys are landing somewhere else.
- A tmux server that is **not on the Mac** gets a lighter status background and a warm
  active-pane border, so the inner session is distinguishable at rest, without
  toggling anything. Detection is `$SSH_CONNECTION` or a `lima-*` hostname — the
  latter because `limactl shell` sets no ssh variables at all. The tmux server
  inherits whichever was true when it started and outlives the connection, so it's a
  strong hint, not proof.

## Dev Containers

**Still worth having, but for a narrower reason than when it was written.** It was
built to keep an agent's blast radius small: Claude Code on the Mac, the repo's
commands in a container. [Lima VMs](#lima-vms) now do that job better — the agent
itself runs in the VM (`vm new work --profile ai --mount ~/code`), so nothing on the
Mac is exposed, not just the command execution.

What devcontainers still do that a VM does not: give a repo a **pinned, in-repo
toolchain** that VS Code and your teammates get identically. That is orthogonal to
isolation, and it is why this stays.

Run them **inside a VM** with the `docker` feature, which installs a real docker engine
there (the devcontainer CLI shells out to `docker` specifically, so containerd is not a
substitute):

```sh
vm new work --profile docker --profile ai --mount ~/code
vm shell work
cd ~/code/myrepo && dx npm test
```

The [`devcontainer`](https://github.com/devcontainers/cli) CLI is installed, and this
repo ships a [`.devcontainer/`](.devcontainer) so a repo's `git`/build/test commands run
**inside a container** — with commit signing and push that still go through your
**host 1Password agent**, no key or token ever entering the container.

How it works:

- The container is given an SSH agent **socket**, exposed as `SSH_AUTH_SOCK` — never a
  key. Which agent is behind it depends on where the engine runs, and `dx` picks:
  - **Mac (OrbStack / Docker Desktop)**: the Mac's 1Password agent, at the engine's
    magic `/run/host-services/ssh-auth.sock` (the real socket is outside their VM and
    cannot be bind-mounted). This is `devcontainer.json`'s default.
  - **Lima VM with the forwarded agent**: the same agent one hop further — the socket
    `ssh.forwardAgent` put in the VM's filesystem, which dockerd there can mount.
  - **Isolated VM (`ai`)**: there is no agent, and docker refuses to start a container
    whose bind source does not exist — so `dx` asks `git-signing agent` for a private
    one at a fixed path, holding that VM's own key. The container signs with the VM's
    key without the key ever entering it.
- [`.devcontainer/setup.sh`](.devcontainer/setup.sh) then runs the same
  [`git-signing`](#git-signing-and-auth) the VMs use (`setup --agent`): `gpg.format=ssh`,
  the *github*-named key out of the agent or the only one there, and git's stock
  `ssh-keygen` signer, since macOS-only `op-ssh-sign` is absent in a container.
- **Push** follows the box too. `dx` tells the container whether the box reaches GitHub
  over SSH (through the agent) or over HTTPS, and in a VM it passes the VM's `gh`
  token for the one command being run (`GH_TOKEN`, not written anywhere in the
  container) — so `dx git push` and `dx gh pr create` work in an isolated VM with only
  that box's token. On the Mac the token is *your account's*, so there `dx` passes
  nothing but the socket.
- A forwarded agent's socket path changes with every ssh session, and a container
  keeps the one it was created with. `dx` notices when that socket is gone and says so;
  **`dx --rebuild`** recreates the container. (The isolated VM's local agent has a
  fixed path, so it does not have this problem.)
- From the host, run repo commands through the **`dx`** wrapper
  ([`~/.local/bin/dx`](cli/dx.go)): `dx git commit -m …`,
  `dx git push`, `dx npm test`. It brings the container up on first use and
  `devcontainer exec`s into it.
- **Run signing commands in the foreground.** Signing/push pop a 1Password approval
  on the host; a backgrounded `dx git commit` gets no click and signing fails.
  (This is the "1Password for both" choice — autonomous-but-for-one-approval, not
  fully hands-off. A dedicated offline signing key would remove the popup; not used,
  to keep everything on the 1Password key.)
- **Other repos:** copy this `.devcontainer/` as a template — keep the agent mount +
  signing wiring, swap the image/features + `postCreate` for that project's toolchain.

VS Code can also bootstrap the dotfiles inside any container: set
`"dotfiles.repository": "eigenmannmartin/dotenv"`
(+ `"dotfiles.installCommand": "install.sh"`) in your VS Code settings; the host-only
bits skip themselves inside containers. That path gets the plain `core` default, so
set `DOTENV_FEATURES` in the container's environment if you want the dev toolchain —
this repo's own [`.devcontainer/setup.sh`](.devcontainer/setup.sh) defaults itself to
`core,devlite` for exactly that reason (`devlite`, not `dev`: you are already inside a
container, so the container clients have nothing local to talk to). `dx` itself ships
only with `devlite`/`dev`, since it needs the devcontainer CLI.

## Cisco VPN (Entra ID SSO) from the Lima VM

[`cisco-vpn`](home/dot_local/bin/executable_cisco-vpn.tmpl) connects this *headless*
VM to a Cisco AnyConnect gateway even though the SAML/Entra ID login needs a browser
(Linux-only — on the Mac itself a real browser and the Brewfile cover this):

```sh
cisco-vpn install          # one-time: openconnect (>= 9.00) + vpnc-scripts via apt
cisco-vpn vpn.example.com  # connect (Ctrl-C disconnects; extra args pass through)
```

openconnect's **external-browser** SAML flow prints the IdP URL (and drops it on
the Mac clipboard via OSC 52) instead of spawning a browser, then listens on
loopback port `29786` for the completion redirect. Lima auto-forwards guest
listeners to the host, so you open the URL **on the Mac**, log in to Entra ID there
(MFA and all), and the browser's final `localhost:29786` redirect lands back inside
the VM.
Requires the head-end to allow external-browser SAML
(`authentication saml external-browser`); embedded-webview-only gateways can't do
console SSO. When the session eventually expires the command exits — rerun it and
redo the browser login (there's no headless token refresh; brief network drops
reconnect on their own).

**Embedded-only head-ends** — where plain mode dies with `No SSO handler` because
the gateway forces the *embedded* AnyConnect webview (e.g. `vpn.unisg.ch`) — use
the `sso` subcommand, which still runs entirely in the VM:

```sh
sudo apt install pipx && pipx install openconnect-saml   # one-time
cisco-vpn sso vpn.unisg.ch/priv
```

[`openconnect-saml`](https://github.com/mschabhuettl/openconnect-saml) (maintained
[openconnect-sso](https://github.com/vlaci/openconnect-sso) fork) supplies the
webview openconnect lacks. Install the base package only — the `[gui]`/`[chrome]`
extras need a display.

The catch, and why `cisco-vpn sso` does more than shell out: **embedded mode never
calls back to localhost.** Unlike the external-browser flow, the ASA ends the login
on its own page (`sso-v2-login-final`) and leaves the token in the *browser* as the
cookie named by `sso-v2-token-cookie-name` — `acSamlv2Token` on HSG, and not
HttpOnly. So `cisco-vpn sso` prints the login URL (also OSC 52'd to your clipboard)
and then relays that cookie into openconnect-saml's waiting callback server.
openconnect-saml then does the `auth-reply` POST that swaps the SAML token for the
real `webvpn` session cookie, which is what openconnect consumes. The session cookie
never hits your terminal.

**Automating that last inch** — load
[`browser-extension/vpn-token-relay`](browser-extension/vpn-token-relay) as an
unpacked extension in Chrome on the Mac (`chrome://extensions` → Developer mode →
Load unpacked). It watches for the token cookie on the gateway and POSTs it to the
callback itself, so the login is hands-free: open the URL, authenticate, tunnel up.
It can read cookies for the configured gateway only, and sends to loopback only.
Falling back: `cisco-vpn sso` still prints a one-click **bookmarklet**, and still
accepts a pasted token.

`cisco-vpn cookie` is the same handoff from a cookie you obtained some other way.

Ctrl-C on an SSO session logs out server-side and burns the cookie — rerun to
reconnect. And the zero-setup alternative remains: connect on the Mac with Cisco
Secure Client, since Lima's user-mode networking re-originates guest traffic as
host traffic, so the VM rides the host tunnel, DNS included.

To use the tunnel the *other* way — a browser on the Mac reaching intranet sites
through the VM — see [`vm proxy`](#browse-through-a-vms-vpn).

### Running it as a service

```sh
cisco-vpn sso vpn.unisg.ch/priv -b   # connect, then detach
cisco-vpn status [-v]                # interface, routes, DNS, traffic counters
cisco-vpn health                     # is traffic actually FLOWING? (probe via tunnel)
cisco-vpn heal                       # …and suspend+resume it if not
cisco-vpn suspend                    # drop the tunnel, KEEP the session
cisco-vpn resume                     # reconnect, no browser
cisco-vpn stop                       # disconnect AND log out
cisco-vpn install-service            # on boot: resume; every minute: heal if wedged
```

All of this rides on how openconnect handles signals: **SIGINT/SIGTERM log the session
off** (the cookie dies with it), **SIGHUP disconnects without logging off** (the cookie
stays usable), and **SIGUSR1** makes it dump connection stats. So `stop` is a real
logout, while `suspend` leaves a session you can `resume` without touching a browser.
The session (host, cookie, fingerprint) is saved to
`~/.local/state/dotenv/vpn.session`, mode 0600, on the VM's own disk — deliberately
*not* in the shared login store, since that would hand one VM's VPN session to every
other VM.

`install-service` is what makes it survive a **reboot**, and it exists for one reason:
systemd stops services with SIGTERM, which openconnect treats as a clean logout — so
without a unit that sets `KillSignal=SIGHUP`, rebooting kills the very session you were
trying to keep. Sessions still expire server-side; when that happens `resume` fails and
says so, and you redo the SSO login.

**The wedge, and the watchdog.** A host sleep often leaves the tunnel *looking* up —
openconnect alive, `tun0` present, routes installed — while nothing flows, which from
the outside is indistinguishable from healthy. `health` therefore probes *through*
the tunnel: targets come from `~/.config/dotenv/vpn-probe` (or `$CISCO_VPN_PROBE`) —
`host[:port]`, a URL, or `dns:<ip>`, one per line, any one answering = healthy — and
default to the **DNS servers the VPN itself pushed** (filtered to ones actually
routed via the tunnel, so `--routes` restrictions and `--no-vpn-dns` don't produce
false alarms; with `--no-vpn-dns` and no probe file there is nothing to probe with,
and `health` says so instead of guessing). `heal` is that probe plus the fix you'd
type by hand — suspend && resume — and `install-service` now also installs
**`cisco-vpn-watch.timer`**, which runs `heal --auto` every minute: two failing
sweeps 8s apart count as wedged (one blip doesn't bounce the tunnel), the reconnect
goes through `systemctl restart cisco-vpn` (whose `KillSignal=SIGHUP` makes a
restart literally suspend+resume, and keeps openconnect out of the timer's own
soon-to-be-torn-down cgroup), and the result is verified by probing again — with
the saved session carrying its `--routes`/`--no-vpn-dns` narrowing along, so an
automatic resume never silently widens into a full tunnel.

The watchdog also knows what is *not* a wedge, and leaves those alone: while the
**gateway itself is unreachable** it just waits — the uplink is down (Mac asleep,
cable out), a reconnect can't help, and no strike is recorded, so a transient
outage never turns into a give-up; a young openconnect with no tun device yet is a
**login in progress** (10-minute grace); `cisco-vpn suspend` and `systemctl stop
cisco-vpn` are **deliberate** (respected until you `resume`/`start` — a reboot
still resumes, as before: that's the boot unit's job); and auto-reconnects are
capped at **3 per hour**, so a flaky probe target can't bounce a healthy tunnel
all day. After **3 failed heals in a row** it parks itself — the session has
almost always expired server-side, which only a human with a browser can fix —
and `cisco-vpn status` shows why; a manual `heal`, a `resume`, or a fresh `sso`
login resets it. Connections also pass `--force-dpd 30` now, so openconnect's own
dead-peer detection catches most wedges within 30s and reconnects on the same
cookie; the watchdog is the backstop for the states DPD sleeps through.

One failure mode needs more than a probe: the tunnel still *flows* but the DNS
config itself is gone (systemd-resolved restarted and forgot the per-link entries,
or something rewrote `resolv.conf`). Probes would happily pass while every corporate
lookup fails — so `health` also checks that the resolvers the VPN pushed (recorded
by the connect shim in `~/.local/state/dotenv/vpn.dns`) are still configured, and
treats their loss as wedged: the heal's suspend+resume re-runs the connect script,
which re-registers them.

`status` reads the tunnel device from `/sys/class/net/<dev>/statistics` and finds the
process by pid file, falling back to a process scan so a foreground session is still
visible (it labels which one it found). `-v` additionally sends SIGUSR1 and tails
openconnect's own report — cipher, DTLS vs TLS, reconnects.

### Restricting what goes through the tunnel

```sh
cisco-vpn sso vpn.unisg.ch/priv --routes 130.0.0.0/8
printf '10.1.0.0/16\n192.168.50.0/24\n' > ~/.config/dotenv/vpn-routes   # or set it once
cisco-vpn sso vpn.unisg.ch/priv --no-vpn-dns    # keep this VM's resolver too
```

openconnect passes the head-end's config to `vpnc-script` through the environment,
and `vpnc-script` installs one route per `CISCO_SPLIT_INC_<n>_*` triple — falling back
to a **default route through the tunnel** when `CISCO_SPLIT_INC` is unset. So every
connect generates a shim that rewrites those variables and then hands off to the real
`vpnc-script`. That beats fixing up `ip route` after the fact: there's no race, and it
re-applies on every reconnect. Setting a *lower* count also masks any extra ranges the
server pushed, since the loop only reads indices below it — and it narrows a
full-tunnel group just as well as a split one. The shim lives at
`~/.local/state/dotenv/vpn-connect-script`, not in a temp file: openconnect re-runs
it on every DPD reconnect and on disconnect, long after the wrapper has exited.

**DNS is the shim's other job.** Left alone, `vpnc-script` replaces `resolv.conf`
wholesale — and on a systemd-resolved box it does so by writing *through* the
`/etc/resolv.conf` symlink into resolved's own generated stub file. That's two
outages in one: resolved regenerates that file whenever it pleases (a restart from
`unattended-upgrades` is enough) and silently drops the VPN DNS mid-session — the
classic "the VPN loses DNS from time to time", invisible to any tunnel probe because
the tunnel is fine — and until then *every* lookup in the VM, public included, rides
resolvers only reachable through the tunnel, so any wedge kills all DNS. So when
systemd-resolved is up, the shim keeps `vpnc-script` away from `resolv.conf` and
registers the pushed resolvers **per-link** instead (`resolvectl dns/domain <tun>`):
with `--routes`, only the VPN's search domain (plus the matching reverse zones) is
routed to them and public lookups stay on the local resolver; without `--routes`
they become the lookup default — still per-link, still nothing for resolved to
clobber, and the config dies with the tun device so disconnects need no restore.
Without resolved, the old file-rewrite behavior remains as the fallback.

`--no-vpn-dns` unsets `INTERNAL_IP4_DNS`/`CISCO_DEF_DOMAIN` entirely, keeping this
VM's resolver untouched. The trade is that intranet hostnames stop resolving, so
you'd address those by IP.

Routes are resolved from `--routes`, then `$CISCO_VPN_ROUTES`, then
`~/.config/dotenv/vpn-routes` (`#` comments allowed), and are validated before
anything connects. Applies to all three modes — plain, `sso` and `cookie`.

## Neovim (LazyVim)

A [LazyVim](https://www.lazyvim.org/) config ships to `~/.config/nvim` (Catppuccin
Macchiato, to match the terminal). On the **first `nvim` launch** it bootstraps
`lazy.nvim` and installs every plugin — give it a moment, then restart nvim.
Verify with `:LazyHealth`. Language support — Go, Python, Docker, k8s-YAML (+ Helm
schemas), Dart, and a DAP debugger — is enabled in
[`lua/plugins/lang.lua`](home/dot_config/nvim/lua/plugins/lang.lua); Mason
auto-installs the LSPs/linters/formatters on first launch. Your own overrides also
live in `lua/plugins/` (e.g.
[`colorscheme.lua`](home/dot_config/nvim/lua/plugins/colorscheme.lua)); the committed
`lazy-lock.json` pins all plugin versions for reproducible installs.

## Host-only vs container-safe

- **Host-only** (ignored in containers via [`home/.chezmoiignore`](home/.chezmoiignore)):
  the `kitty` config (a desktop GUI terminal). The macOS-only 1Password
  `op-ssh-sign` signer is also host-only — containers fall back to signing
  through the forwarded host SSH agent (see [Dev Containers](#dev-containers)).
- **Container-safe**: zsh, tmux, vim, git config. External tools are
  `command -v`-guarded so a barebones image no-ops cleanly. The bridge into a
  container is **terminfo + the forwarded host SSH agent** — keys never enter
  the container.

## 1Password

- SSH auth uses the 1Password agent (`SSH_AUTH_SOCK`, guarded so the forwarded
  agent wins inside containers). Lima VMs get it too — the template sets
  `ssh.forwardAgent`, so `git push` and SSH commit signing work in a VM without any
  key material ever entering it. `vm new` turns that off for VMs with the `ai` feature.
- Commit signing uses `gpg.format = ssh` + 1Password's `op-ssh-sign` on the Mac, and
  the same key through the forwarded agent in a VM — except in an isolated agent VM,
  which gets no agent and signs with its own key. See
  [Git signing and auth](#git-signing-and-auth).

### Secrets into env vars and logins

[`secrets`](cli/secrets.go) resolves `op://` references at the
moment you need them — nothing is written to disk, nothing lingers in your shell:

```sh
secrets run -- terraform apply    # command runs with every ref exported
secrets shell                     # subshell with them exported
secrets get GH_TOKEN              # one value
secrets login atuin|gh|all        # drive a tool's login with them
secrets token                     # set this box's service-account token
secrets ls | secrets check
```

The map lives in `~/.config/dotenv/secrets.env` — plain `NAME=op://vault/item/field`
lines, no secret values, so it is safe to read and safe to keep. chezmoi *creates* it
once and then leaves it alone, so your edits stick.

**Auth in a headless VM**: `op` there can use neither Touch ID nor the desktop app,
so use a 1Password **service account**. Its token lives in
`~/.config/dotenv/op-service-account-token` (0600), and there are two ways to get it
there without it touching argv or shell history:

```sh
secrets token                                          # in the VM: paste it, input hidden
vm new box --profile ai,op --op-token op://Private/box-sa/credential   # from the Mac
```

The second keeps the token in 1Password itself: the Mac's own `op` (Touch ID) reads
the reference and drops the value into that VM's login store. Only the *reference* is
recorded for `vm rebuild`, and a literal token is refused. Either way `dotenv-persist`
keeps the file in the store — one paste for all shared-login VMs, one **per VM** for an
[isolated agent box](#agent-vms-do-not-share-your-logins), which should get a service
account of its own, scoped to the vault it needs. `secrets` reads the file per
invocation and passes it only to `op`, so the token is never in the ambient
environment; direnv's `use_op` does the same, so `.envrc` secrets load in a VM too.
Without a token, `op` falls back to prompting.

`secrets login` runs `dotenv-persist` afterwards, so a fresh login is immediately
captured into the store. `op` itself is installed on first use (the signed 1Password
apt repo on Debian/Ubuntu, the cask on macOS), which keeps it off the critical path of
a fast VM build — or up front with the **`op`** feature (`vm new … --profile op`), when
you would rather wait during the build than at the first `secrets` call.

## Dependencies & platforms

`chezmoi apply` installs the packages for the machine's
[enabled features](#feature-profiles) automatically — no separate step. `core` is
the default, so a plain apply installs the shell and nothing else:

- **macOS**: Homebrew via [`Brewfile`](Brewfile) (core: tmux, atuin, oh-my-posh,
  fzf, ripgrep, bat, eza, zoxide, git-delta, fd, the two zsh plugins, + casks
  kitty & FiraCode Nerd Font, + **lima** for the VMs).
  [`Brewfile.devlite`](Brewfile.devlite) adds neovim, node, jq/yq, gh, git-lfs, mise, direnv,
  lazygit, dust/duf/procs/btop; [`Brewfile.dev`](Brewfile.dev) layers the container
  half on top (**OrbStack** + lazydocker/ctop/dive);
  [`Brewfile.k8s`](Brewfile.k8s) adds k9s/kubecolor/kubectx/stern/helm;
  [`Brewfile.flutter`](Brewfile.flutter) adds fvm + CocoaPods for Flutter/iOS work
  (macOS-only feature — Xcode comes from the App Store, and `~/.zshenv` exports
  `DEVELOPER_DIR` so `xcrun simctl` works over ssh while `xcode-select` still points
  at CommandLineTools). OrbStack
  replaces Docker Desktop and provides the `docker`/`docker compose`/`kubectl`
  CLIs; open the app once after install to finish CLI + helper setup.
- **Debian/Ubuntu**: `apt` for the core set — zsh/tmux/git/ripgrep/fzf/bat (+ `eza`,
  `zoxide`, `git-delta` on 24.04+) — plus official installers for atuin &
  oh-my-posh; kitty + Nerd Font on desktops only (skipped in containers and on
  headless VMs) — atuin is symlinked into `~/.local/bin`, since its installer drops
  it in `~/.atuin/bin`, which only `~/.zshrc` ever puts on PATH; it is run with
  `--non-interactive`, without which it probes for a tty via `exec 3</dev/tty` and
  dies silently under dash during `vm new`, where there isn't one. `devlite` adds
  neovim/python3/nodejs/jq/btop/direnv/gh/git-lfs from apt, pnpm/prettier/devcontainer from npm, and lazygit from its GitHub release;
  `dev` adds lazydocker + dive the same way (no OrbStack — macOS only — so pair it
  with `docker` for an engine); `k8s` adds k9s the same way, plus kubectl from
  dl.k8s.io (macOS gets kubectl from OrbStack, so this is Linux-only), helm from
  get.helm.sh and helmfmt from its GitHub release (that one on macOS too — it has no
  Homebrew formula); `vpn` adds
  openconnect + vpnc-scripts + openconnect-saml, and bind9-dnsutils for the
  watchdog's DNS probe. **`yq`, `gh`, `mise`,
  `git-absorb` and the container tools remain macOS-only** — install them from
  Homebrew-on-Linux or upstream releases if you want them in a VM. LazyVim needs
  Neovim ≥ 0.9 (0.10+ recommended) and a C compiler for treesitter; on older
  Ubuntu install a newer `nvim` + `build-essential`.
- **tpm + tmux plugins**, plus the zsh plugins not in package managers
  (**fzf-tab**, and on Linux autosuggestions + fast-syntax-highlighting), are
  cloned to `~/.local/share` on both. git-delta is wired as git's pager.

Installers are idempotent, self-gating (GUI bits skipped in containers), and live
in [`home/.chezmoiscripts/`](home/.chezmoiscripts). On a fresh Ubuntu workstation
you may still want `chsh -s "$(which zsh)"` to make zsh your login shell.

## Follow-ups (not yet wired)

- More aliases / abbreviations (e.g. zsh-abbr)
- Portable `~/.vimrc` (plain `vim` fallback; Neovim/LazyVim already wired)
- zsh history tuning (fast `compinit -C` available — see the note in `dot_zshrc`)
