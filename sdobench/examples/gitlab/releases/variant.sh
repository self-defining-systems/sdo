#!/usr/bin/env bash
# The pack's scripts for one release variant: releases/<version>/{up,down,images}.sh are symlinks to this file.
# It runs the pack's script of the same name with the variant's pins (GITLAB_PINS) and, when the variant has one,
# its values overlay (GITLAB_VALUES, applied after values-sdobench.yaml). README.md, "Other releases".
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
export GITLAB_PINS="$here/pins.json"
if [ -f "$here/values.yaml" ]; then export GITLAB_VALUES="$here/values.yaml"; else unset GITLAB_VALUES; fi
exec "$here/../../$(basename "$0")" "$@"
