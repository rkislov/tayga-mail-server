#!/bin/sh
set -eu
if ! getent group tayga-gomon >/dev/null; then
    groupadd --system tayga-gomon
fi
if ! getent passwd tayga-gomon >/dev/null; then
    useradd --system --gid tayga-gomon --home-dir /nonexistent --no-create-home --shell /bin/false tayga-gomon
fi
