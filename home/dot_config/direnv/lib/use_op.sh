#!/usr/bin/env bash
# direnv stdlib extension — auto-sourced from ~/.config/direnv/lib/*.sh
# use_op [OP_ACCOUNT=<acct>] NAME=op://vault/item/field ... — export 1Password refs on cd in, unset on cd out.
# All read in one go (one confirmation on the Mac when forwarded); `direnv reload` after rotating a secret.
use_op() {
  if ! has secrets; then
    log_status "secrets not found — skipping 1Password refs"
    return 0
  fi
  local out
  if out="$(DOTENV_OP_FOR=".envrc (direnv use_op)" secrets export "$@")"; then
    eval "$out"
  else
    log_error "could not read the 1Password refs ($*) — secrets check"
  fi
}
