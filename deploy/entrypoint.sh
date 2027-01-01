#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-or-later
# Started as root: gives /config to PUID:PGID and drops to that user. Started
# with `user:` or --user: runs as given. Download folders are never chowned.
set -eu

case "${1:-}" in -*) set -- packwright "$@" ;; esac
die() { echo "packwright entrypoint: $*" >&2; exit 1; }

umask "${UMASK:-022}" || die "UMASK must be an octal mask such as 022"
[ "$(id -u)" = 0 ] || exec "$@"

PUID="${PUID:-1000}"
PGID="${PGID:-1500}"
for v in "$PUID" "$PGID"; do
  case "$v" in '' | *[!0-9]*) die "PUID and PGID must be numbers, as shown by \`id\` on the host" ;; esac
done
dir="${PACKWRIGHT_CONFIG_DIR:-/config}"
mkdir -p "$dir"
# -h: a link changes hands itself, never the file it points to.
find "$dir/" \( ! -user "$PUID" -o ! -group "$PGID" \) -exec chown -h "$PUID:$PGID" {} + || die "can't give $dir to $PUID:$PGID"
for d in "${PACKWRIGHT_INCOMPLETE_DIR:-/downloads/incomplete}" "${PACKWRIGHT_COMPLETE_DIR:-/downloads/complete}"; do
  # A fresh mount belongs to root; only folders made here change hands.
  [ -d "$d" ] || { mkdir -p "$d" && chown "$PUID:$PGID" "$d"; } || die "can't make $d"
done
exec setpriv --reuid="$PUID" --regid="$PGID" --clear-groups --inh-caps=-all --no-new-privs -- "$@"
