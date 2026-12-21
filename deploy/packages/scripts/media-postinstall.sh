#!/bin/sh
set -eu
if [ -d /run/systemd/system ]; then
    systemctl daemon-reload
    systemctl try-restart tayga-gomon.service
fi
printf '%s\n' 'Tayga media: configure /etc/tayga-gomon/media.env and TLS PEM files readable by group tayga-gomon before starting the service.'
