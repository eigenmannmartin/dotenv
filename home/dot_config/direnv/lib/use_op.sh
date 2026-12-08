#!/usr/bin/env bash
# direnv stdlib extension — auto-sourced from ~/.config/direnv/lib/*.sh
# use_op [OP_ACCOUNT=<acct>] NAME=op://vault/item/field ... — export 1Password refs on cd in, unset on cd out.
# Set OP_ACCOUNT (multiple accounts on this machine); run `direnv reload` after rotating a secret (direnv caches until .envrc changes).
use_op() {
  if ! has op; then
    log_status "op CLI not found — skipping secrets"
    return 0
  fi
  local pair name ref val tok="" tokfile="${XDG_CONFIG_HOME:-$HOME/.config}/dotenv/op-service-account-token"
  # A headless VM has no desktop app or Touch ID for op to lean on — only the
  # service-account token `secrets` uses. Hand it to op for these reads alone: it is
  # deliberately not exported, so it never lands in the environment direnv gives the
  # shell (and everything started from it).
  if [ -z "${OP_SERVICE_ACCOUNT_TOKEN:-}" ] && [ -r "$tokfile" ]; then
    tok="$(tr -d '[:space:]' < "$tokfile")"
  fi
  for pair in "$@"; do
    name="${pair%%=*}"; ref="${pair#*=}"
    if [ "$name" = "OP_ACCOUNT" ]; then export OP_ACCOUNT="$ref"; continue; fi
    if val="$(OP_SERVICE_ACCOUNT_TOKEN="${tok:-${OP_SERVICE_ACCOUNT_TOKEN:-}}" op read "$ref" 2>/dev/null)" && [ -n "$val" ]; then
      export "$name=$val"
    else
      log_error "op read failed for $name ($ref) — unlock 1Password / check OP_ACCOUNT & ref (in a VM: secrets check)"
    fi
  done
}
