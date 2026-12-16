#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
set -eu
export PTLIBDIR="$PWD/ptlib" OPENH323DIR="$PWD/h323plus"
cd endpoint
make -j"${JOBS:-2}" HAS_PLUGINS=1 optnoshared
program=$(find . -type f -name tayga-h323-video -print -quit)
test -n "$program"
install -s -m 755 "$program" /usr/local/bin/tayga-h323-video
ldd /usr/local/bin/tayga-h323-video
