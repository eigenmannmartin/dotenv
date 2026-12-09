# dotenv

Personal dotfiles, managed with [chezmoi](https://www.chezmoi.io/). The Mac only
*hosts*: kitty, tmux and [Lima](https://lima-vm.io). All work happens in
purpose-built VMs created with `vm`. (A *dotfiles* repo — nothing to do with `.env`.)

## Bootstrap

```sh
sh -c "$(curl -fsLS https://get.chezmoi.io)" -- -b "$HOME/.local/bin" \
  init --apply https://github.com/eigenmannmartin/dotenv.git
# or, from a clone:  ./install.sh
```

On the Mac this installs [`Brewfile`](Brewfile) (kitty, tmux, Lima) plus `vm`, the VM
template and a minimal `~/.zshrc` — nothing else, whatever the features say. In a Linux box it installs what
`DOTENV_FEATURES` asks for; `vm new` sets that for you.

## VMs

```sh
vm                                   # overview: host, every VM, config
vm new scratch                       # shell only
vm new work --profile dev --mount ~/code
vm new hsg  --profile vpn
vm new box  --profile ai --op-token op://Private/box-sa/credential
vm ssh work                          # its tmux, opened in its mount; starts it if needed
vm ssh work cmd… | vm shell work | vm start|stop|rm work | vm ls
vm resize work --cpus 8 --memory 16  # disk can only grow
vm rebuild work [new options…]       # delete + recreate as it was made
vm autostart work [on|off]           # start at Mac login
vm update --all [--system] [--clean] # dotfiles; apt upgrade; free disk
vm doctor [--fix]                    # check host + VMs, repair what is safe to
```

Tab completes `vm`'s commands, options, profiles and VM names (zsh, on the Mac).

**VS Code.** In a VM, `code ./asdf` (or `code` for the current directory) opens it in VS
Code on the Mac, connected to the VM over Remote-SSH: a folder in a window of its own, a
file in an editor; the editor's terminal and extensions run in the VM. `chezmoi apply`
adds one `Include` line for Lima's ssh configs to the top of `~/.ssh/config`; VS Code
offers to install Remote-SSH the first time. Only for a VM that shares the Mac's agent:
over Remote-SSH the remote can run code on the Mac. An isolated ai VM gets the editor in
the Mac's browser instead (openvscode-server in the VM, behind a token; `CODE_WEB=1`
asks for it anywhere), which gives the VM nothing on the Mac but a tab. Like `vm
shell`, Remote-SSH rides Lima's connection, so signing and pushing from VS Code use the
agent of whatever started the VM.

| Profile | Adds | cpu / GiB RAM / GiB disk |
|---|---|---|
| _(none)_ | zsh, tmux, prompt, atuin, fzf/ripgrep/bat/eza/zoxide/delta/fd | 2 / 2 / 20 |
| `dev` | neovim + LazyVim, lazygit, wt, node, pnpm, jq, direnv, gh; kubectl, k9s, stern, helm; docker + compose, devcontainer CLI + `dx` for [devcontainers](#dev-containers) | 4 / 8 / 80 |
| `vpn` | openconnect + [`cisco-vpn`](#cisco-vpn-entra-id-sso-from-the-lima-vm), nothing else (a proxy box) | 2 / 2 / 20 |
| `ai` | `dev` + Claude Code, Codex, [Backlog.md](#backlogmd-boards) — **isolated**, see below | 4 / 8 / 80 |

`ai` includes `dev`; `vpn` combines with either (`--profile dev,vpn`). Project tools
belong in the project's [devcontainer](#dev-containers), not in a profile. `--op-token`
also installs the 1Password CLI. Size is the largest per column, capped to the Mac's
cores and half its RAM; `--cpus/--memory/--disk` win.

**Mounts.** The Mac's home is not shared. `--mount DIR[:ro]` shares a directory;
`~/.config/dotenv/vm-mounts` lists the ones every VM gets.

**Overview and doctor.** `vm` (or `vm overview`) prints the host's cores and RAM, what
the running VMs hold, and per VM: state, size, real disk use, features, login store,
agent forwarding, proxy, autostart. `vm doctor` checks the host (template, memory
overcommit, login-store permissions, stale proxies and records; on the Mac also the
Brewfile, `~/.gitconfig` entries that run a tool that is gone, what an earlier Brewfile
installed and what chezmoi no longer manages there) and then each running VM from inside
(dotfiles behind, disk, restart needed, failed units, logins not in the store, git
identity, signing, auth). `--fix` repairs what has one obvious repair and leaves the rest
as warnings; it exits 1 while anything is left. On the Mac, in a terminal, it also asks
whether to uninstall those old Homebrew packages and move those files aside (into
`~/.local/state/dotenv/removed`): all, each in turn, or not now; what you keep for good
(`k`) is listed in `~/.config/dotenv/doctor-keep` and not offered again. In a VM the same check is
`dotenv-maint doctor [--fix]`.

**Terminal state.** tmux in a VM saves its sessions, windows, panes, directories and
scrollback every 15 minutes while you are attached, and whenever you detach
(`prefix`+`C-s` now). It restores them when tmux first starts after a boot — so
`vm ssh work` after a Mac reboot or `vm stop` brings the layout back; `prefix`+`C-r`
restores by hand. The saves live in the VM's login store on the Mac, so they also
survive `vm rebuild`. Programs are relaunched, not resumed: editors, `k9s`, `lazygit`,
`btop`, and `claude --continue`.

**Proxy — browse through a VM's VPN.** A `vpn` VM sets this up by itself: `vm new`
installs cisco-vpn's service (resume at boot, heal when wedged), starts the VM at Mac
login and keeps its proxy up. Only the first VPN login is yours (`vm ssh hsg`, then
`cisco-vpn sso <gateway> -b`); after that `vm proxy open hsg` is all it takes.

```sh
vm proxy hsg [port]          # SOCKS5 on :1080, DNS resolved in the VM
vm proxy open hsg [url]      # …and a Chrome window (own profile) that uses it
vm proxy autostart hsg       # keep it up: at login, re-checked every minute
vm proxy status | stop [name] | autostart off hsg
```

## Logins and isolation

Logins (gh, git identity, the op service-account token, a VM's own signing key)
are symlinked into a small directory on the Mac by `dotenv-persist`, so they survive
`vm rebuild`.

| | login store | Mac's SSH agent |
|---|---|---|
| normal VM | `--logins shared`: one store for all such VMs | forwarded |
| `ai` VM | `--logins own`: a store only this VM sees | **not** forwarded |

An agent box therefore has its own gh token, its own 1Password service account and its
own signing key, and can reach none of yours. `--logins shared|own|none` and
`--forward-agent` override either half. Existing VMs keep what they were created with
until rebuilt.

## Git signing and auth

`vm new` runs `git-signing setup` in the mode that fits the VM:

- **Forwarded agent**: signs and pushes over SSH with your 1Password key; the approval
  prompt appears on the Mac, no key enters the VM. `vm ssh` shares one
  connection per VM and agent, which stays until the VM stops. `vm shell` uses Lima's
  connection, which carries the agent of whatever started the VM — after an autostart at
  login that is not 1Password's.
- **Isolated VM**: signs with its own key (`~/.ssh/id_ed25519_vm`, kept in its store —
  add the `.pub` to GitHub once as a signing key) and pushes over HTTPS with its own
  `gh` token; `git@github.com:` remotes are rewritten.

`git-signing status` shows the result; `git-signing auth --ssh|--https` switches push.

The resulting `~/.gitconfig` names no path of the box: the agent key is set as a
`key::` literal, our files as `~/…`. So any devcontainer that copies it (VS Code does,
on every attach, and forwards the agent) signs with no setup of its own. A config from
an earlier version is rewritten by `git-signing setup` or `dotenv-maint doctor --fix`.

## Dev Containers

Devcontainers stay: a VM isolates, a devcontainer pins a repo's toolchain. Run them in
any `dev` or `ai` VM:

```sh
vm new work --profile ai --mount ~/code
vm ssh work                          # a mount keeps its Mac path; tmux opens in it
cd myrepo
dx npm test                          # dx git commit …, dx git push, dx --rebuild
```

[`dx`](cli/dx.go) brings the repo's devcontainer up and execs into it. The container
gets an SSH agent **socket**, never a key — the forwarded agent, or in an isolated VM a
local agent holding that VM's key — and the VM's `gh` token for the one command.
[`.devcontainer/setup.sh`](.devcontainer/setup.sh) wires signing and push inside with
the VM's own `git-signing`, which `dx` mounts read-only, and the VM's git identity —
also into `~/.config/git/identity`, which the `~/.gitconfig` VS Code copies in includes.
A forwarded socket changes per ssh connection; `dx` says when the container's is stale
(`dx --rebuild`). Run signing commands in the foreground: the 1Password prompt needs a
click. For another repo, copy [`.devcontainer/`](.devcontainer) and swap the image.

## Secrets (1Password)

```sh
secrets run -- terraform apply    # every ref in ~/.config/dotenv/secrets.env exported
secrets get GH_TOKEN | secrets read op://Dev/db/password | secrets shell | secrets ls
secrets login atuin|gh|all | secrets check
secrets token                     # paste this box's service-account token (hidden)
```

`secrets.env` holds `NAME=op://vault/item/field` lines, no values. In a VM, op is one of:

- **The Mac's 1Password, scoped and confirmed.** On the Mac, `vm op work 'op://Dev/*'
  'op://Private/GitHub/token'` lets `work` ask for exactly that (`/*` covers everything
  below it); anything else is refused on the Mac before op runs. A request shows an alert
  on the Mac with the VM, what asks there (an `op` command, `secrets`, or a `.envrc`), its
  directory and the refs: Return allows once, ⌘Return those refs for 10 minutes, ⇧⌘Return
  the whole scope for 10 minutes (either until `vm op` sets or ends the scope), Esc denies; Tab
  moves between the buttons, as `chezmoi apply` turns on macOS Keyboard navigation.
  1Password's own Touch ID prompt comes on top, at most once per 10 minutes of use.
  `use_op` and `secrets run` ask once for all their refs (`secrets run`
  does not mask values in its output here). No token or session enters the VM: it
  reaches the Mac through the ssh connection that `vm` keeps open to it. The account is
  the one `OP_ACCOUNT` names when you run `vm op`, else op's default. `vm op work` shows
  the scope, `vm op work off` ends it, and setting it again also restores a lost forward.
  `~/.local/state/dotenv/op-work.log` on the Mac lists each request and its answer.
  A VM has no scope until you give it one, and `vm rm` removes it.
- **A service-account token** in `~/.config/dotenv/op-service-account-token`, for a VM that
  runs without you at the Mac: `vm new … --op-token op://…` fills it (only the reference
  is recorded). Limit the service account to a vault of its own.

direnv's `use_op`, every `secrets` command and `op` itself use whichever the VM has, so
scripts written for op run unchanged: with a token `op` is the real 1Password CLI; through
the Mac, `op read`, `op run`, `op inject` and `op whoami` work (no masking; templates and
env files as op reads them), and other op commands say they need a token.

## The tools

`vm`, `dx`, `secrets`, `git-signing`, `dotenv-persist` and `dotenv-maint` are one Go
binary ([`cli/`](cli), `~/.local/bin/dotenv-tools`) that chezmoi symlinks under each
name; each has `--help`. `chezmoi apply` builds it from the checkout whenever `cli/`
changes, and no machine needs Go installed for that:

- **In a VM or container**, [`cli/build.sh`](cli/build.sh) uses the box's Go if it has
  one, and otherwise downloads the toolchain from go.dev to a temp dir, builds, and
  deletes it again.
- **On the Mac**, the same script runs inside a throwaway Lima VM (`dotenv-build`, no
  mounts) that cross-compiles for macOS and is deleted afterwards.

Develop with `go -C cli test ./... && sh cli/build.sh ~/.local/bin/dotenv-tools`.

## What goes where

| | Mac (host) | VM / container |
|---|---|---|
| Terminal | kitty config + theme, tmux config and its popups (`M-f` projects, `M-s` ssh) | tmux config, terminfo for kitty |
| Shell | a minimal `~/.zshrc` (1Password agent socket), `~/.zshenv`, `~/.zprofile` | full zsh: oh-my-posh prompt, atuin, fzf-tab, aliases |
| Tools | `vm`, the Lima template | `dx`, `secrets`, `git-signing`, `dotenv-persist`, `dotenv-maint`, `cisco-vpn`, … |
| Configs | — | nvim, lazygit, gh-dash, direnv, k9s, git ignore — by feature |

[`home/.chezmoiignore`](home/.chezmoiignore) decides; chezmoi stops managing a file
that becomes ignored but does not delete it.

## Per-project prompt badge

Folders under `~/code` (in a VM also the Mac's mounted `~/code`, which keeps its Mac
path; anywhere else with `DOTENV_CODE_ROOT`) get a colored badge at the start of the
prompt so you always know which project you're in (e.g. `hsg` = green, `bechterew` = blue).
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
| `prefix`+`g` | **lazygit** — stage hunks, rebase, stash (Catppuccin + delta) |
| `prefix`+`Tab` | **extrakto** — fuzzy-grab any path / SHA / pod-name / URL off the screen |

**Prompt** also gains a **transient prompt** (past lines collapse to a `❯`, red on failure); on the left the **VM** (`󰒋 name`), path, git (changes, ahead/behind, stash `≡n`) and **language versions** (node, python + venv, go, rust — only in a project that uses them and only if the tool is installed); on the right **VPN** state (`󰖂 up/suspended/blocked/off`, only where cisco-vpn is installed), **op** (`󰢁 mac` forwarded to the Mac's 1Password, `token` with a service account), the **SSH agent** (`󰣀 n` keys, red when empty or missing; checked every 30 s), exit code, exec-time when >2s and clock. **Tooltips** replace the right side while you type a command: the kube context (`󱃾 ctx:ns`, peach on a remote cluster) for kubectl/k/k9s/helm, the AWS profile for aws/terraform, the GCP project for gcloud, the Azure subscription for az. **`ssh`** auto-uses `kitten ssh` inside kitty so terminfo/colors work on every remote.

Kubernetes — part of the `dev` profile:

| Command | What it does |
|---|---|
| `k9s` | full-screen TUI for Kubernetes — Catppuccin Macchiato skin (blue-accented), configured to show full logs |
| `helm` | install, upgrade & inspect apps packaged as Helm charts |

**More dev tooling** — the `dev` profile:

| Command | What it does |
|---|---|
| `jq` | query & transform JSON (`-o json`, API output) |
| `gh` / `ghd` | GitHub CLI (PRs/issues/reviews) + `gh dash` TUI dashboard (Catppuccin) |
| `wt switch -c <branch>` | a linked git **worktree** in a sibling dir, and cd into it (worktrunk: `wt list`, `wt merge`, `wt remove`; `gwt`/`gwt-rm` where it is missing) |
| `g gs gd gl gco gp gpl` | git shorthands that expand as you type (zsh-abbr), so history keeps the real command; `k` for kubectl |
| `btop` | system monitor (CPU/mem/net/processes) |
| kitty `ctrl+shift+p>…` | hints: grab a path (`f`), file:line (`n`), git hash (`h`), or line (`l`) off the screen |

**atuin sync** — shell history syncs to a self-hosted server on the home network.
Set `sync_address` in [`atuin/config.toml`](home/dot_config/atuin/config.toml), then
`secrets login atuin` (see [Secrets](#secrets-1password)) — or by hand,
`atuin login -u <user> -k <key>` + `atuin sync`. One history everywhere; log a new or
rebuilt VM in again with `secrets login atuin` (atuin keeps the login in its database).

## Backlog.md boards

[Backlog.md](https://github.com/MrLesk/Backlog.md) (with the `ai` feature) keeps a
project's tasks as markdown in the repo, with a terminal board and a web UI.

```sh
backlog init "my project" && backlog task create "..."
backlog board                              # kanban in the terminal
backlog browser                            # web UI; opens on the Mac at localhost:6420
backlog config set autoOpenBrowser false   # no browser in a VM
backlog completion install --shell zsh
echo 'backlog/' >> .git/info/exclude       # keep the board (and AGENTS.md) out of the repo
```

Lima forwards guest loopback ports to the Mac, so the web UI needs no forwarding; two
VMs on the same port collide (`--port`). A board in a repo on a `--mount` already lives
on the Mac. For a repo cloned inside the VM, `dotenv-persist project backlog` moves it
into the login store so it survives a rebuild.

## tmux inside tmux

Unavoidable here: a tmux on the Mac, then `vm ssh hsg` into the VM's own tmux. Two
servers, one `C-a`, and the outer one eats every keystroke.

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

## Cisco VPN (Entra ID SSO) from the Lima VM

[`cisco-vpn`](home/dot_local/bin/executable_cisco-vpn.tmpl) (the `vpn` feature)
connects a headless VM to a Cisco AnyConnect gateway whose SAML login needs a browser.
The script's own comments explain the mechanics; this is the usage.

```sh
cisco-vpn vpn.example.com            # external-browser SAML: open the printed URL on the Mac
cisco-vpn sso vpn.unisg.ch/priv      # gateways that force the embedded webview
cisco-vpn sso vpn.unisg.ch/priv -b   # …detached
cisco-vpn status [-v] | health | heal
cisco-vpn suspend | resume           # drop the tunnel but keep the session (no browser)
cisco-vpn stop                       # disconnect and log out
cisco-vpn install-service            # resume on boot; heal if wedged (vm new does this)
```

- The login URL is printed and copied to the Mac clipboard. Lima forwards the guest's
  loopback callback port, so you log in **on the Mac** and the redirect lands in the VM.
- `sso` mode ends with a token cookie in the browser instead of a callback. Load
  [`browser-extension/vpn-token-relay`](browser-extension/vpn-token-relay) unpacked in
  Chrome on the Mac to hand it over automatically; otherwise use the printed
  bookmarklet or paste the token.
- The session is saved in the VM (`~/.local/state/dotenv/vpn.session`, 0600), never in
  the login store. When it expires server-side, log in again.
- A Mac sleep can leave the tunnel up but dead. `health` probes through it (targets in
  `~/.config/dotenv/vpn-probe`, default: the DNS servers the VPN pushed); the service's
  watchdog suspends and resumes it, and gives up after three failed heals.
- Limit what is routed with `--routes 10.1.0.0/16` or `~/.config/dotenv/vpn-routes`;
  `--no-vpn-dns` keeps the VM's own resolver. With systemd-resolved the VPN's DNS is
  registered per link, so public lookups keep working.
- A browser on the Mac reaches intranet sites through the VM with [`vm proxy`](#vms).

## Neovim (LazyVim)

A [LazyVim](https://www.lazyvim.org/) config ships to `~/.config/nvim` (Catppuccin
Macchiato, to match the terminal). On the **first `nvim` launch** it bootstraps
`lazy.nvim` and installs every plugin — give it a moment, then restart nvim.
Verify with `:LazyHealth`. Language support — Python, Docker, k8s-YAML (+ Helm
schemas), and a DAP debugger — is enabled in
[`lua/plugins/lang.lua`](home/dot_config/nvim/lua/plugins/lang.lua); Mason
auto-installs the LSPs/linters/formatters on first launch. Your own overrides also
live in `lua/plugins/` (e.g.
[`colorscheme.lua`](home/dot_config/nvim/lua/plugins/colorscheme.lua)); the committed
`lazy-lock.json` pins all plugin versions for reproducible installs.

## Platforms

- **macOS** (host): Homebrew, [`Brewfile`](Brewfile) only.
- **Debian/Ubuntu** (VMs, containers): apt plus upstream installers, per feature — see
  the [package script](home/.chezmoiscripts/run_onchange_after_20-install-packages.sh.tmpl).

Features are frozen into `~/.config/chezmoi/chezmoi.toml` at `chezmoi init`; re-run
`DOTENV_FEATURES=… ./install.sh` to change them.
