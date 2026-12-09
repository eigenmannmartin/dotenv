#!/usr/bin/env bash
# direnv stdlib extension — auto-sourced from ~/.config/direnv/lib/*.sh
# use_op [OP_ACCOUNT=<acct>] NAME=op://vault/item/field ... — export 1Password refs on cd in, unset on cd out.
# `secrets read` finds op's auth (the Mac's, or this VM's token); `direnv reload` after rotating a secret.
use_op() {
  if ! has secrets; then
    log_status "secrets not found — skipping 1Password refs"
    return 0
  fi
  local pair name ref val
  for pair in "$@"; do
    name="${pair%%=*}"; ref="${pair#*=}"
    if [ "$name" = "OP_ACCOUNT" ]; then export OP_ACCOUNT="$ref"; continue; fi
    if val="$(secrets read "$ref" 2>/dev/null)" && [ -n "$val" ]; then
      export "$name=$val"
    else
      log_error "could not read $name ($ref) — secrets check"
    fi
  done
}
