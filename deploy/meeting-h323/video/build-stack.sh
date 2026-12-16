#!/bin/sh
set -eu
pt=ptlib-d9de1a58180cffc7189c109609cecfacdfd9bc87
hs=h323plus-a3f1801f564f0a3d752ad2f3036b3b3f030c3d7a
fetch() {
    if [ -n "${SOURCE_DIR:-}" ]; then
        cp "$SOURCE_DIR/$1.tar.gz" "$1.tar.gz"
    else
        curl -fsSL "https://codeload.github.com/willamowius/${1%-*}/tar.gz/${1##*-}" -o "$1.tar.gz"
    fi
    echo "$2  $1.tar.gz" | sha256sum -c -
    mkdir "$3"
    tar -xf "$1.tar.gz" -C "$3" --strip-components=1
}
fetch "$pt" dc787603ec6b01d26fc7a6a7b711bb504261183ff5305dc8e44480a81b970778 ptlib
fetch "$hs" 9a02991fda81852cd473aa1eaa2ed53f88509dec15692fe4efff851456e45ced h323plus
export PTLIBDIR=$PWD/ptlib OPENH323DIR=$PWD/h323plus
cd "$PTLIBDIR"
./configure --disable-openssl --disable-openldap --disable-plugins --enable-video --disable-v4l --disable-v4l2 --disable-alsa
make -j"${JOBS:-4}" optnoshared
cd "$OPENH323DIR"
./configure --enable-minsize --enable-h239 --enable-video
make -j"${JOBS:-4}" HAS_PLUGINS=1 optnoshared
