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
vm new work --profile devlite --mount ~/code
vm new hsg  --profile vpn
vm new lab  --profile k8s,vpn
vm new box  --profile ai,op --op-token op://Private/box-sa/credential
vm attach work                       # start if needed, attach to its tmux
vm shell work | vm ssh work | vm start|stop|rm work | vm ls
vm resize work --cpus 8 --memory 16  # disk can only grow
vm rebuild work [new options…]       # delete + recreate as it was made
vm autostart work [on|off]           # start at Mac login
vm update --all [--system] [--clean] # dotfiles; apt upgrade; free disk
vm doctor [--fix]                    # check host + VMs, repair what is safe to
```

| Profile | Adds | cpu / GiB RAM / GiB disk |
|---|---|---|
| `min` | zsh, tmux, prompt, atuin, fzf/ripgrep/bat/eza/zoxide/delta/fd | 2 / 2 / 20 |
| `devlite` | neovim + LazyVim, lazygit, node, jq, direnv, gh, devcontainer CLI + `dx` | 2 / 4 / 30 |
| `dev` | `devlite` + lazydocker, dive | 2 / 4 / 40 |
| `k8s` | kubectl, k9s, sofka, helm, helmfmt, argocd | 2 / 4 / 40 |
| `vpn` | openconnect + [`cisco-vpn`](#cisco-vpn-entra-id-sso-from-the-lima-vm) | 2 / 4 / 30 |
| `ai` | Claude Code, Codex, [Backlog.md](#backlogmd-boards) — **isolated**, see below | 4 / 8 / 60 |
| `docker` | docker engine + compose, for [devcontainers](#dev-containers) | 4 / 8 / 80 |
| `op` | the 1Password CLI up front | 2 / 2 / 20 |
| `full` | all of it | 4 / 8 / 80 |

Profiles combine; everything but `min` and `op` includes `devlite`. Size is the largest
per column, capped to the Mac's cores and half its RAM; `--cpus/--memory/--disk` win.

**Mounts.** The Mac's home is not shared. `--mount DIR[:ro]` shares a directory;
`~/.config/dotenv/vm-mounts` lists the ones every VM gets.

**Overview and doctor.** `vm` (or `vm overview`) prints the host's cores and RAM, what
the running VMs hold, and per VM: state, size, real disk use, features, login store,
agent forwarding, proxy, autostart. `vm doctor` checks the host (template, memory
overcommit, login-store permissions, stale proxies and records) and then each running
VM from inside (dotfiles behind, disk, restart needed, failed units, logins not in the
store, git identity, signing, auth). `--fix` repairs what has one obvious repair and
leaves the rest as warnings; it exits 1 while anything is left. In a VM the same check
is `dotenv-maint doctor [--fix]`.

**Terminal state.** tmux in a VM saves its sessions, windows, panes, directories and
scrollback every 15 minutes (`prefix`+`C-s` now) and restores them when tmux first
starts after a boot — so `vm attach work` after a Mac reboot or `vm stop` brings the
layout back. The saves live in the VM's login store on the Mac, so they also survive
`vm rebuild`. Programs are relaunched, not resumed: editors, `k9s`, `lazygit`, `btop`,
and `claude --continue`.

**Proxy — browse through a VM's VPN.**

```sh
vm proxy hsg [port]          # SOCKS5 on :1080, DNS resolved in the VM
vm proxy open hsg [url]      # …and a Chrome window (own profile) that uses it
vm proxy autostart hsg       # keep it up: at login, re-checked every minute
vm proxy status | stop [name] | autostart off hsg
```

## Logins and isolation

Logins (atuin, gh, git identity, the op service-account token, a VM's own signing key)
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

`vm new` runs `git-signing setup`, which picks the mode:

- **Forwarded agent**: signs and pushes over SSH with your 1Password key; the approval
  prompt appears on the Mac, no key enters the VM.
- **Isolated VM**: signs with its own key (`~/.ssh/id_ed25519_vm`, kept in its store —
  add the `.pub` to GitHub once as a signing key) and pushes over HTTPS with its own
  `gh` token; `git@github.com:` remotes are rewritten.

`git-signing status` shows the result; `git-signing auth --ssh|--https` switches push.

## Dev Containers

Devcontainers stay: a VM isolates, a devcontainer pins a repo's toolchain. Run them in
a VM with the `docker` feature:

```sh
vm new work --profile docker,ai --mount ~/code
vm shell work
cd ~/code/myrepo && dx npm test      # dx git commit …, dx git push, dx --rebuild
```

[`dx`](cli/dx.go) brings the repo's devcontainer up and execs into it. The container
gets an SSH agent **socket**, never a key — the forwarded agent, or in an isolated VM a
local agent holding that VM's key — and the VM's `gh` token for the one command.
[`.devcontainer/setup.sh`](.devcontainer/setup.sh) runs the same `git-signing` inside.
A forwarded socket changes per ssh session; `dx` says when the container's is stale
(`dx --rebuild`). Run signing commands in the foreground: the 1Password prompt needs a
click. For another repo, copy [`.devcontainer/`](.devcontainer) and swap the image.

## Secrets (1Password)

```sh
secrets run -- terraform apply    # every ref in ~/.config/dotenv/secrets.env exported
secrets get GH_TOKEN | secrets shell | secrets ls | secrets check
secrets login atuin|gh|all
secrets token                     # paste this box's service-account token (hidden)
```

`secrets.env` holds `NAME=op://vault/item/field` lines, no values. A headless VM
authenticates with a service-account token in `~/.config/dotenv/op-service-account-token`;
`vm new … --op-token op://…` fills it from the Mac's 1Password (only the reference is
recorded). direnv's `use_op` uses the same token.

## The tools

`vm`, `dx`, `secrets`, `git-signing`, `dotenv-persist` and `dotenv-maint` are one Go
binary ([`cli/`](cli), `~/.local/bin/dotenv-tools`) that chezmoi symlinks under each
name. `chezmoi apply` builds it when Go is installed and otherwise downloads the
[`cli-latest`](https://github.com/eigenmannmartin/dotenv/releases/tag/cli-latest)
release [CI](.github/workflows/cli.yml) publishes from `main`. Each has `--help`.
Develop with `go test ./cli && go build -o ~/.local/bin/dotenv-tools ./cli`.

## What's managed today

| Target | Notes |
|---|---|
| `~/.zshrc` | 1Password SSH-agent wiring (guarded), **opt-in tmux auto-start** (`TMUX_AUTOSTART=1`; off by default, skipped in tmux/VS Code/devcontainers/CI), **modern CLI aliases** (eza/bat) + plugins (autosuggestions, fast-syntax-highlighting, zoxide, fzf-tab), **Esc-Esc → sudo** |
| `~/.zshenv` | `PATH` for **non-interactive** shells — read by every zsh, so `ssh vm claude` finds `~/.local/bin` |
| `~/.zprofile` | Homebrew init on the Mac, + the same PATH for login shells |
| `~/.tmux.conf` | `C-a` prefix, vim nav, **Catppuccin v2** block status line (host·ip·session), **popups** (M-f sessionizer, prefix+g lazygit, prefix+Tab extrakto), resurrect/continuum (periodic save; auto-restore in VMs), **nested-session F12 toggle + remote tint** |
| `~/.config/kitty/kitty.conf` | **opaque** (`background_opacity 1.0`), FiraCode Nerd Font, `macos_option_as_alt right` (left Option types `@{}[]`), square tabs, no cursor-trail — **host-only** |
| `~/.config/kitty/current-theme.conf` | Catppuccin-Macchiato palette (generated by `kitten themes`) — **host-only** |
| `~/.config/oh-my-posh/config.omp.json` | Catppuccin prompt: per-project **color bar**, **git status**, **transient** + **right-prompt**, **kube-context guard** |
| `~/.config/nvim` | **LazyVim** + Catppuccin Macchiato + **lang extras** (Go/Py/Docker/k8s/Helm/Dart + DAP); `lazy-lock` pinned |
| `~/.config/atuin/config.toml` | atuin shell history — **synced to the home-network server** (set `sync_address`) |
| `~/.config/{k9s,sofka,lazygit,gh-dash,direnv}` | k9s (blue skin + full logs), sofka (Macchiato skin), lazygit & gh-dash themes, direnv `use_op` secrets helper |
| `~/.config/git/ignore` | global gitignore (git reads it with no config) — currently `.backlog/` |
| `~/.config/dotenv/secrets.env` | `op://` references for [`secrets`](#secrets-1password) — **created once, never overwritten** |
| `~/.local/bin/dotenv-tools` | [the Go binary](#the-tools) behind `vm`, `dx`, `secrets`, `git-signing`, `dotenv-persist`, `dotenv-maint` (each a symlink to it) |
| `~/.lima/_templates/dotenv.yaml` + `~/.local/bin/vm` | [Lima VMs](#vms) — **host-only** |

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

Container & Kubernetes inspection — the `dev` and `k8s` features (the engine itself
comes from `docker`):

| Command | What it does |
|---|---|
| `lazydocker` | TUI dashboard for Docker — containers, images, volumes, logs |
| `dive` | explore a Docker image layer by layer to find wasted space |
| `k9s` | full-screen TUI for Kubernetes — Catppuccin Macchiato skin (blue-accented), configured to show full logs |
| `helm` | install, upgrade & inspect apps packaged as Helm charts |
| `helmfmt` | format the Go-template side of a chart (`{{ if }}`/`range` indentation) without touching its YAML |

**More dev tooling** — the `devlite` feature:

| Command | What it does |
|---|---|
| `jq` | query & transform JSON (`-o json`, API output) |
| `gh` / `ghd` | GitHub CLI (PRs/issues/reviews) + `gh dash` TUI dashboard (Catppuccin) |
| `gwt <branch>` | spin up a linked git **worktree** in a sibling dir (`gwt-rm` removes it) |
| `btop` | system monitor (CPU/mem/net/processes) |
| `cisco-vpn` | Cisco AnyConnect VPN with **Entra ID SSO** from the headless VM — see [below](#cisco-vpn-entra-id-sso-from-the-lima-vm) |
| kitty `ctrl+shift+p>…` | hints: grab a path (`f`), file:line (`n`), git hash (`h`), or line (`l`) off the screen |

**atuin sync** — shell history syncs to a self-hosted server on the home network.
Set `sync_address` in [`atuin/config.toml`](home/dot_config/atuin/config.toml), then
`secrets login atuin` (see [Secrets](#secrets-1password)) — or by hand,
`atuin login -u <user> -k <key>` + `atuin sync`. One history everywhere; the login
itself survives VM rebuilds via [`dotenv-persist`](#logins-and-isolation).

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
  moves it into the [shared store](#logins-and-isolation) under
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

## Cisco VPN (Entra ID SSO) from the Lima VM

[`cisco-vpn`](home/dot_local/bin/executable_cisco-vpn.tmpl) connects this *headless*
VM to a Cisco AnyConnect gateway even though the SAML/Entra ID login needs a browser:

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
through the VM — see [`vm proxy`](#vms).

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

## Platforms

- **macOS** (host): Homebrew, [`Brewfile`](Brewfile) only; of the configs below it gets
  kitty, tmux and its popup helpers, and nothing else.
- **Debian/Ubuntu** (VMs, containers): apt plus upstream installers, per feature —
  see the [package script](home/.chezmoiscripts/run_onchange_after_20-install-packages.sh.tmpl).
  GUI bits (kitty, fonts) are skipped on headless boxes and in containers.

Features are frozen into `~/.config/chezmoi/chezmoi.toml` at `chezmoi init`; re-run
`DOTENV_FEATURES=… ./install.sh` to change them. Installers are idempotent.
