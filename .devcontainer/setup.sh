#!/usr/bin/env bash
# postCreate: wire commit signing and push to the agent socket mounted at $SSH_AUTH_SOCK
# (see devcontainer.json). No key enters the container.
set -uo pipefail

# In dotenv itself, also apply the dotfiles. devlite, not dev: this is already a
# container. Non-fatal, so signing still gets wired.
if [ -f .chezmoiroot ] && [ -x ./install.sh ]; then
  DOTENV_FEATURES="${DOTENV_FEATURES:-core,devlite}" ./install.sh \
    || echo "WARN: dotfiles apply had issues — continuing to wire git signing."
fi

git config --global user.name  "Martin Eigenmann"
git config --global user.email "github@eigenmannmartin.ch"

# The same git-signing the VMs use: the VM's own binary, which dx mounts, or the one the
# dotfiles just built.
if [ -x /usr/local/bin/dotenv-tools ]; then
  gs() { /usr/local/bin/dotenv-tools git-signing "$@"; }
elif [ -x "$HOME/.local/bin/git-signing" ]; then
  gs() { "$HOME/.local/bin/git-signing" "$@"; }
else
  echo "ERROR: no git-signing in this container — commit signing and push are NOT wired." >&2
  echo "       Create it from a VM with dx (dx --rebuild), which brings the tool along." >&2
  exit 1
fi

# --agent: a container never holds a key itself. DOTENV_GIT_AUTH (from dx) picks SSH or
# HTTPS-with-gh-token for push.
if gs setup --agent --force; then
  echo "==> devcontainer: commit signing wired to the agent at $SSH_AUTH_SOCK"
else
  echo "WARN: commit signing left off — no usable key in the agent at ${SSH_AUTH_SOCK:-?}."
  echo "      Fix signing in the VM first (git-signing status), then: bash .devcontainer/setup.sh"
  gs auth || true   # an HTTPS push needs no key
fi
