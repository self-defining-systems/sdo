#!/usr/bin/env bash
# Load every image the pinned chart renders into the kind cluster's nodes (idempotent;
# deploy/load-images.sh keeps digest references), so a new copy never pulls from a registry.
#   images.sh          load them
#   images.sh --list   print them, one per line (what deploy/node-image.sh bakes into a node image)
set -euo pipefail
cd "$(dirname "$0")"
export PATH=$HOME/.local/go/bin:$HOME/.local/bin:$PATH
CLUSTER="${KIND_CLUSTER:-${SDOBENCH_KIND_CLUSTER:-sdobench}}"  # the lane sdobench passes wins over the shell default
CACHE="${SDOBENCH_CACHE:-$HOME/.cache/sdobench}/gitlab"
PINS="${GITLAB_PINS:-pins.json}"   # a release variant (README.md, "Other releases") sets GITLAB_PINS and GITLAB_VALUES
pin() { python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["gitlab_chart"][sys.argv[2]])' "$PINS" "$1"; }
ARCHIVE="$CACHE/$(pin name)-$(pin version).tgz"
mkdir -p "$CACHE"
if ! [ -f "$ARCHIVE" ] || [ "$(sha256sum "$ARCHIVE" | cut -d' ' -f1)" != "$(pin sha256)" ]; then
  curl -fsSL --retry 3 -o "$ARCHIVE.part.$$" "$(pin url)" && mv "$ARCHIVE.part.$$" "$ARCHIVE"
fi
BUILD=$(mktemp -d "$CACHE/images.XXXXXX")
trap 'rm -rf "$BUILD"' EXIT
cp -r chart "$BUILD/chart"
tar -xzf "$ARCHIVE" -C "$BUILD/chart/charts"
images=$(helm template gitlab "$BUILD/chart" -f values-sdobench.yaml ${GITLAB_VALUES:+-f "$GITLAB_VALUES"} ${SDOBENCH_VALUES:+-f "$SDOBENCH_VALUES"} |
  sed -n 's/^[[:space:]]*image:[[:space:]]*"\{0,1\}\([^" ]*\)"\{0,1\}[[:space:]]*$/\1/p' | sort -u)
if [ "${1:-}" = --list ]; then echo "$images"; exit 0; fi
../../deploy/load-images.sh "$CLUSTER" $images
