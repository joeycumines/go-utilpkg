#!/bin/sh

# ==============================================================================
# SCRIPT: run-on-linux.sh
# PURPOSE:
#   Executes a command in an ephemeral Linux container holding the current
#   working-tree state of this repository (tracked and untracked, non-ignored
#   files), mirroring hack/run-on-windows.sh.
#
# USAGE:
#   hack/run-on-linux.sh [command] [arguments...]   (defaults to `make all`)
#
# ENVIRONMENT:
#   GO_IMAGE        Container image (default: golang:<go.work go version>).
#   GO_MOD_VOLUME   Docker volume caching /go/pkg/mod (default: gomodcache).
#
# The shared archive producer checks the complete snapshot before Docker starts.
# It disables macOS metadata, and the container rejects AppleDouble "._*" files
# that would otherwise be read as fuzz corpus entries and source files.
# ==============================================================================

set -eu

REPO_ROOT=$(cd "$(dirname "$0")/.." && pwd -P)

if [ "$#" -eq 0 ]; then
  set -- make all
fi

GO_VERSION=$(sed -n 's/^go \([0-9][0-9.]*\)$/\1/p' "$REPO_ROOT/go.work")
if [ -z "$GO_VERSION" ] && [ -z "${GO_IMAGE:-}" ]; then
  echo "run-on-linux.sh: cannot read the go version from go.work; set GO_IMAGE" >&2
  exit 2
fi
GO_IMAGE=${GO_IMAGE:-golang:$GO_VERSION}
GO_MOD_VOLUME=${GO_MOD_VOLUME:-gomodcache}

ARCHIVE_DIR=$(mktemp -d "${TMPDIR:-/tmp}/go-utilpkg-linux.XXXXXX")
ARCHIVE_DIR=$(cd "$ARCHIVE_DIR" && pwd -P)
trap 'rm -rf "$ARCHIVE_DIR"' 0
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# Arguments reach the container as positional parameters, never re-parsed.
CONTAINER_SCRIPT='
set -eu
mkdir /src
cd /src
tar --warning=no-unknown-keyword -xf -
stray=$(find . -name "._*" -print -quit)
if [ -n "$stray" ]; then
  echo "run-on-linux.sh: AppleDouble file in archive: $stray" >&2
  exit 2
fi
exec "$@"
'

echo ">>> Running in $GO_IMAGE: $*" >&2

sh "$REPO_ROOT/hack/archive-worktree.sh" "$REPO_ROOT" "$ARCHIVE_DIR/source.tar"
docker run --rm -i -v "$GO_MOD_VOLUME:/go/pkg/mod" "$GO_IMAGE" \
  sh -c "$CONTAINER_SCRIPT" run-on-linux "$@" < "$ARCHIVE_DIR/source.tar"
