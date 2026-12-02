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
# The archive is built exactly like run-on-windows.sh: COPYFILE_DISABLE=1 and
# --no-mac-metadata stop macOS tar from emitting AppleDouble "._*" files, which
# the go tool would otherwise read as fuzz corpus entries and source files.
# The container refuses to run if any such file arrives anyway.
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

TAR_CREATE_FLAGS="--null -T - -c -f -"
case "$(uname -s)" in
  Darwin) TAR_CREATE_FLAGS="--no-mac-metadata $TAR_CREATE_FLAGS" ;;
esac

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

(cd "$REPO_ROOT" &&
  git ls-files -c -o --exclude-standard -z |
  perl -0ne 'print if -e' |
  COPYFILE_DISABLE=1 tar $TAR_CREATE_FLAGS) |
  docker run --rm -i -v "$GO_MOD_VOLUME:/go/pkg/mod" "$GO_IMAGE" \
    sh -c "$CONTAINER_SCRIPT" run-on-linux "$@"
