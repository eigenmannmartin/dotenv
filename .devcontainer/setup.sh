#!/usr/bin/env bash
# postCreate for the dotenv devcontainer: apply the dotfiles, then wire git commit signing + push
# to the agent socket mounted at $SSH_AUTH_SOCK (=/ssh-agent) — the Mac's 1Password agent, or inside
# a Lima VM whichever agent that VM has (see ~/.local/bin/dx). No key enters the container.
set -uo pipefail

# 1) Apply the dotfiles (chezmoi; the package installer is container-aware + self-gating). Non-fatal:
#    even if a package step fails, we still want signing wired below.
#    A devcontainer exists to run a repo's build/test commands, so it needs the dev
#    toolchain — without this it would get the "core" default (shell only) and lose
#    the very thing it is for. "devlite" and not "dev": we are already inside a
#    container, so the container clients have nothing local to talk to. Override from
#    the environment to build a leaner (or heavier) one.
DOTENV_FEATURES="${DOTENV_FEATURES:-core,devlite}" ./install.sh \
  || echo "WARN: dotfiles apply had issues — continuing to wire git signing."

# 2) Git identity — matches the host git identity (a GitHub-verified email) for the "Verified" badge.
git config --global user.name  "Martin Eigenmann"
git config --global user.email "github@eigenmannmartin.ch"

# 3) Commit signing + git auth, both through the agent socket mounted at /ssh-agent.
#    git-signing is the same script the VMs use, so a container signs exactly like the
#    box around it: with your 1Password key where that agent is the forwarded one, with
#    the VM's own key where it is an isolated VM's local agent. --agent because a
#    container never holds a key itself; "github" is matched against the agent's key
#    names first (the 1Password item title), and a lone key is taken as it is.
#    DOTENV_GIT_AUTH (from dx, via devcontainer.json) picks SSH or HTTPS-with-gh-token
#    for push; in SSH mode this also trusts github.com's host key.
#    The repo's own copy is the fallback for when step 1 could not apply the dotfiles.
_gs="$HOME/.local/bin/git-signing"
[ -x "$_gs" ] || _gs="$(cd "$(dirname "$0")/.." && pwd)/home/dot_local/bin/executable_git-signing"
if [ -f "$_gs" ] && bash "$_gs" setup --agent --force; then
  echo "==> dotenv devcontainer: commit signing wired to the agent at $SSH_AUTH_SOCK."
else
  echo "WARN: commit signing left off — no usable key in the agent at ${SSH_AUTH_SOCK:-?}."
  echo "      On the Mac: unlock 1Password. In a VM: run 'git-signing setup' there first."
  echo "      Then re-run: bash .devcontainer/setup.sh"
  # Auth is still worth wiring: an HTTPS push needs no key at all.
  [ -f "$_gs" ] && bash "$_gs" auth || true
fi

echo "==> dotenv devcontainer ready. From the host, run repo commands with:  dx <cmd>   (e.g. dx git commit -m ...)"
