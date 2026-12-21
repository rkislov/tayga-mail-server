#!/bin/sh
set -eu
case "${1:-}" in
    remove|0)
        if [ -d /run/systemd/system ]; then
            systemctl stop tayga-gomon.service
            systemctl disable tayga-gomon.service >/dev/null 2>&1 || true
        fi
        ;;
esac
