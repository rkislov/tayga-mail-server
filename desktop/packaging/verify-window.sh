#!/bin/sh
# Launch only the initial local screen in an isolated container without network.
set -eu
/tmp/usr/bin/tayga-desktop >/tmp/tayga.log 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true' EXIT
if ! timeout 30 xdotool search --sync --onlyvisible --name 'Тайга' >/dev/null; then
    cat /tmp/tayga.log >&2
    exit 1
fi
echo 'Tayga window detected'
