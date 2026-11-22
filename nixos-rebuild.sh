#!/bin/bash

set -euo pipefail

host="${1}"

base_dir=$(readlink -f "$(dirname "${0}")")

overrides=()
if [[ -n "${TIX_LOCAL:-}" ]]; then
  tix_dir=$(readlink -f "${TIX_LOCAL}")
  [[ -d "${tix_dir}/.git" ]] || { echo "TIX_LOCAL=${TIX_LOCAL}: not a git checkout" >&2; exit 1; }
  echo "tix from ${tix_dir} (tracked files, committed or not)" >&2
  overrides=(--override-input tix "git+file://${tix_dir}" --no-write-lock-file)
fi

# nix ignores flake.nix's nixConfig substituters (vicinae's cachix) without --accept-flake-config
# --sudo: build as the user, whose ssh agent can fetch the private tix input; root only activates
nixos-rebuild switch --sudo --flake "path:${base_dir}#${host}" --show-trace --accept-flake-config "${overrides[@]}"
