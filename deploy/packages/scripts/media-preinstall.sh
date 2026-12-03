#!/bin/sh
set -eu
if ! getent group tayga-media >/dev/null; then
    groupadd --system tayga-media
fi
if ! getent passwd tayga-media >/dev/null; then
    useradd --system --gid tayga-media --home-dir /nonexistent --no-create-home --shell /bin/false tayga-media
fi
