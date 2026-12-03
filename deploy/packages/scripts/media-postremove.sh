#!/bin/sh
set -eu
case "${1:-}" in
    remove|purge|0)
        if [ -d /run/systemd/system ]; then systemctl daemon-reload; fi
        ;;
esac
# Keep the account, TLS keys and media.env during removal and upgrades.
