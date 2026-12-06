#!/bin/sh

# Create a complete working-tree archive before a platform runner transfers it.
# Usage: archive-worktree.sh REPOSITORY OUTPUT [additional tar creation flags]
# Callers supply an absolute OUTPUT in their private temporary directory and
# own its lifetime. Each producer must succeed; a pipeline would hide failures
# on POSIX shells without pipefail and could still deliver a valid partial tar.
set -eu

REPOSITORY=$1
OUTPUT=$2
shift 2

STAGING=$(mktemp -d "$OUTPUT.XXXXXX")
trap 'rm -rf "$STAGING"' 0
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

case "$(uname -s)" in
  Darwin) set -- --no-mac-metadata "$@" ;;
esac

(
  cd "$REPOSITORY"
  # Git can warn about an unreadable directory and still exit successfully.
  # Any enumeration diagnostic prevents us from certifying a complete snapshot.
  LIST_STATUS=0
  git ls-files -c -o --exclude-standard -z > "$STAGING/listed" 2> "$STAGING/diagnostics" || LIST_STATUS=$?
  if [ "$LIST_STATUS" -ne 0 ] || [ -s "$STAGING/diagnostics" ]; then
    cat "$STAGING/diagnostics" >&2
    [ "$LIST_STATUS" -ne 0 ] || LIST_STATUS=1
    exit "$LIST_STATUS"
  fi
  # Omit tracked deletions, not inaccessible paths or dangling symlinks.
  # TMPDIR may be inside the repository; do not archive our own staging files.
  perl -MCwd=getcwd -MErrno=ENOENT,ENOTDIR -0ne '
    BEGIN { $staging = shift @ARGV; $root = getcwd() . "/" }
    next if index($root . $_, $staging . "/") == 0;
    if (lstat) { print }
    elsif ($! != ENOENT && $! != ENOTDIR) { die "cannot inspect $_: $!\n" }
  ' "$STAGING" < "$STAGING/listed" > "$STAGING/present"
  COPYFILE_DISABLE=1 tar "$@" --null -T "$STAGING/present" -c -f "$STAGING/archive"
)
mv "$STAGING/archive" "$OUTPUT"
