#!/usr/bin/env bash
# postCreate: apply the dotfiles, then wire commit signing and push to the agent socket
# mounted at $SSH_AUTH_SOCK (see devcontainer.json). No key enters the container.
set -uo pipefail

# devlite, not dev: this is already a container. Non-fatal, so signing still gets wired.
DOTENV_FEATURES="${DOTENV_FEATURES:-core,devlite}" ./install.sh \
  || echo "WARN: dotfiles apply had issues — continuing to wire git signing."

git config --global user.name  "Martin Eigenmann"
git config --global user.email "github@eigenmannmartin.ch"

# The same git-signing the VMs use. --agent: a container never holds a key itself.
# DOTENV_GIT_AUTH (from dx) picks SSH or HTTPS-with-gh-token for push.
_gs="$HOME/.local/bin/git-signing"
if [ -x "$_gs" ] && "$_gs" setup --agent --force; then
  echo "==> devcontainer: commit signing wired to the agent at $SSH_AUTH_SOCK"
else
  echo "WARN: commit signing left off — no usable key in the agent at ${SSH_AUTH_SOCK:-?}."
  echo "      Fix signing in the VM first (git-signing status), then: bash .devcontainer/setup.sh"
  [ -x "$_gs" ] && "$_gs" auth || true   # an HTTPS push needs no key
fi
