#!/usr/bin/env bash
# After every apply, in a VM: re-link the login store and wire the shared git identity.
# Not run_onchange_: what it reacts to is the store mount appearing.
set -eu

[ "$(uname -s)" = Darwin ] && exit 0
[ -x "$HOME/.local/bin/dotenv-persist" ] || exit 0
"$HOME/.local/bin/dotenv-persist" link || echo "WARN: dotenv-persist failed — logins are VM-local" >&2

# ~/.config/git/identity is seeded from the Mac by `vm new` and kept in the store, so a
# rebuilt VM can commit at once. Included, not copied: one file moves every VM.
command -v git >/dev/null || exit 0
# shellcheck disable=SC2088  # the ~ is literal on purpose: git expands it when read
if ! git config --global --get-all include.path 2>/dev/null | grep -qxF '~/.config/git/identity'; then
  git config --global --add include.path '~/.config/git/identity'
fi
# --includes: given --global, git reads that one file and skips its includes.
if [ -z "$(git config --global --includes user.email 2>/dev/null)" ]; then
  echo "WARN: no git identity on this box — commits will fail. Write ~/.config/git/identity"
  echo "      (all VMs sharing the store), or: git config --global user.email you@example.com"
fi
