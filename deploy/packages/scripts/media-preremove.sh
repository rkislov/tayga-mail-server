#!/bin/sh
set -eu
case "${1:-}" in
    remove|0)
        if [ -d /run/systemd/system ]; then
            systemctl stop tayga-media.service
            systemctl disable tayga-media.service >/dev/null 2>&1 || true
        fi
        ;;
esac
