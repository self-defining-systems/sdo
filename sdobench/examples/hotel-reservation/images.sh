#!/usr/bin/env bash
# Build (or pull) the hotelReservation images and load them into the kind cluster (idempotent).
#
#   images.sh           build the app image when absent, then load every image into the nodes that lack it
#   images.sh --list    print the images, one per line (no build, no cluster): the app image first
#
# The app image is built locally, so its tag names its content: sdobench/hotel:dsb-<DSB commit>-<Dockerfile sha256>,
# from the pinned upstream commit and the pinned Dockerfile hash (a source whose Dockerfile differs is refused). A
# mutable tag (the old sdobench/hotel:dev) let hosts silently hold different builds under one name. With HOTEL_SRC
# (a hotelReservation directory of your own) the tag is sdobench/hotel:src-<hash of every file under it>; up.sh
# deploys whatever tag this prints. HOTEL_IMAGE overrides the tag outright.
set -euo pipefail
export PATH=$HOME/.local/go/bin:$HOME/.local/bin:$PATH
CLUSTER="${KIND_CLUSTER:-sdobench}"
# Upstream source (only needed when the image is absent): HOTEL_SRC=<dir with the Dockerfile>, or a
# pinned clone of DeathStarBench kept in $SDOBENCH_CACHE (default ~/.cache/sdobench) and reused.
DSB_URL="${DSB_URL:-https://github.com/delimitrou/DeathStarBench.git}"
DSB_COMMIT=6ecb09706140f8730b5385c08f1386c654c3c526
DOCKERFILE_SHA256=99651371ef0722a273bbef9c496608593257f4a2a13ec1f3246bdd1b7c048d4a
CACHE="${SDOBENCH_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/sdobench}"
THIRD_PARTY=(mongo:4.4.6 memcached:1.6.7 hashicorp/consul:1.22.3 jaegertracing/all-in-one:1.62.0)

# tree_hash DIR: one hash of every file's path and content under DIR (sorted, so the same tree gives the same hash)
tree_hash() {
  (cd "$1" && find . -type f -not -path './.git/*' -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum | cut -c1-12)
}
if [ -n "${HOTEL_IMAGE:-}" ]; then
  IMAGE=$HOTEL_IMAGE
elif [ -n "${HOTEL_SRC:-}" ]; then
  [ -f "$HOTEL_SRC/Dockerfile" ] || { echo "hotel: HOTEL_SRC=$HOTEL_SRC has no Dockerfile" >&2; exit 1; }
  IMAGE="sdobench/hotel:src-$(tree_hash "$HOTEL_SRC")"
else
  IMAGE="sdobench/hotel:dsb-${DSB_COMMIT:0:12}-${DOCKERFILE_SHA256:0:8}"
fi
if [ "${1:-}" = --list ]; then printf '%s\n' "$IMAGE" "${THIRD_PARTY[@]}"; exit 0; fi

if ! docker image inspect "$IMAGE" >/dev/null 2>&1; then
  if [ -z "${HOTEL_SRC:-}" ]; then
    CLONE="$CACHE/DeathStarBench-${DSB_COMMIT:0:12}"
    if [ ! -f "$CLONE/hotelReservation/Dockerfile" ]; then
      mkdir -p "$CACHE"
      TMP="$(mktemp -d "$CACHE/.clone.XXXXXX")"
      git -C "$TMP" init -q
      git -C "$TMP" fetch -q --depth 1 "$DSB_URL" "$DSB_COMMIT" \
        || { rm -rf "$TMP"; echo "hotel: cannot fetch $DSB_URL@$DSB_COMMIT; set HOTEL_SRC to a hotelReservation checkout" >&2; exit 1; }
      git -C "$TMP" checkout -q FETCH_HEAD
      # atomic and safe against a concurrent lane: a complete clone is never replaced or removed under its reader
      [ -e "$CLONE" ] && mv "$CLONE" "$CLONE.stale.$$" && rm -rf "$CLONE.stale.$$"
      mv -T "$TMP" "$CLONE" 2>/dev/null || rm -rf "$TMP"
    fi
    HOTEL_SRC="$CLONE/hotelReservation"
  fi
  [ -f "$HOTEL_SRC/Dockerfile" ] || { echo "hotel: HOTEL_SRC=$HOTEL_SRC has no Dockerfile" >&2; exit 1; }
  case "$IMAGE" in
  sdobench/hotel:dsb-*)
    got=$(sha256sum "$HOTEL_SRC/Dockerfile" | cut -d' ' -f1)
    [ "$got" = "$DOCKERFILE_SHA256" ] || { echo "hotel: $HOTEL_SRC/Dockerfile is not the pinned one ($got, want $DOCKERFILE_SHA256): not tagging it $IMAGE" >&2; exit 1; } ;;
  esac
  docker build -t "$IMAGE" "$HOTEL_SRC"
fi
# nodes that hold an image are left alone; a failed docker pull or kind load falls back to the node's own crictl pull
# (not for $IMAGE when it is only built locally: it is in no registry, so a node cannot pull it)
exec "$(dirname "$0")/../../deploy/ensure-images.sh" "$CLUSTER" "$IMAGE" "${THIRD_PARTY[@]}"
