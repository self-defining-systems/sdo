#!/usr/bin/env bash
# Fails if a tracked file names an outside ops benchmark. The names are kept
# base64-encoded so this script does not name them itself. Scoped to the directory holding scripts/ (the
# repository root, or the subdirectory this tree lives in inside a larger repository), from any working directory.
set -euo pipefail
cd "$(dirname "$0")/.."
pattern=$(printf '%s' 'c3JlZ3ltfGFpb3BzbGFifGl0YmVuY2h8aW5mcmFiZW5jaHxvcHNiZW5jaA==' | base64 -d)
if git grep -nIiE "$pattern" -- . ':!scripts/check-names.sh'; then
  echo "error: outside benchmark names found (see above)" >&2
  exit 1
fi
