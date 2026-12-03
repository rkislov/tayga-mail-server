#!/bin/sh
set -eu
if [ -d /run/systemd/system ]; then
    systemctl daemon-reload
    systemctl try-restart tayga-media.service
fi
printf '%s\n' 'Tayga media: configure /etc/tayga-media/media.env and TLS PEM files readable by group tayga-media before starting the service.'
