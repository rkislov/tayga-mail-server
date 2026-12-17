#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Build on the target distribution so the FFmpeg / bcg729 ABIs match.
set -eu
cd "$(dirname "$0")"
output=$(pwd)/tayga-audio
set -- -O2 -Wall -Wextra -Werror -fstack-protector-strong -D_FORTIFY_SOURCE=2 \
    -Wl,-z,relro,-z,now -o "$output" codec.c
if [ -n "${G7221_TARBALL:-}" ]; then
    # Optional. Supply a local archive only after reviewing upstream terms.
    echo "027ebb6d6ca6054623aee779a6fe14289536a89ff0d5ab179acacb513c0c27d0  $G7221_TARBALL" | sha256sum -c -
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    tar -xf "$G7221_TARBALL" -C "$tmp" --strip-components=1
    (cd "$tmp" && autoreconf -fi && ./configure --disable-shared && make -j2)
    set -- "$@" -DWITH_G7221 -I"$tmp/src" "$tmp/src/.libs/libg722_1.a" -lm
fi
# shellcheck disable=SC2046
cc "$@" $(pkg-config --cflags --libs spandsp libavcodec libavutil libswresample libbcg729)
chmod 0755 "$output"
"$output" --probe
