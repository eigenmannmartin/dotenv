#!/usr/bin/env bash
# dotenv bootstrap: install chezmoi if needed and apply this repo. Safe to re-run.
#   DOTENV_FEATURES=core,devlite ./install.sh    (default: core; see home/.chezmoidata.toml)
# The choice is frozen into ~/.config/chezmoi/chezmoi.toml; re-run to change it.
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if ! command -v chezmoi >/dev/null 2>&1; then
  if command -v brew >/dev/null 2>&1; then
    brew install chezmoi
  else
    BINDIR="$HOME/.local/bin"
    mkdir -p "$BINDIR"
    sh -c "$(curl -fsLS https://get.chezmoi.io)" -- -b "$BINDIR"
    export PATH="$BINDIR:$PATH"
  fi
fi

# --force only where chezmoi could not have prompted anyway (no /dev/tty: provisioning,
# devcontainer postCreate) — there it would abort instead and run no scripts. The test
# is opening /dev/tty, which is what chezmoi does; `[ -t 0 ]` is not the same thing.
if ( exec 3</dev/tty ) 2>/dev/null; then
  chezmoi init --apply --source "$REPO_DIR"
else
  chezmoi init --apply --force --source "$REPO_DIR"
fi

echo "dotenv: applied. Re-apply later with: chezmoi apply"
