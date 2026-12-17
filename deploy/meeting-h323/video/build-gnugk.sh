#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Run in the video Dockerfile's build stage. Supply an upstream source
# archive in /input, and mount /output for the binary and license.
set -eu
export PTLIBDIR=/build/ptlib OPENH323DIR=/build/h323plus
echo '87420141d8156c1cee5d464b496239710907147036314fc81999495eda7684b4  /input/gnugk.tar.gz' | sha256sum -c -
mkdir /build/gatekeeper
cd /build/gatekeeper
tar xzf /input/gnugk.tar.gz --strip-components=1
# The H.450-disabled H323Plus profile still needs the SoftPBX declaration
# for RerouteCall in this pinned upstream revision.
sed -i '26i#include "SoftPBX.h"' ProxyChannel.cxx
touch configure
./configure --disable-h46017 --disable-h46023
make -j"${JOBS:-3}" HAS_PLUGINS=1 optnoshared
program=$(find . -type f -name gnugk -print -quit)
test -n "$program"
install -s -m 755 "$program" /output/gnugk
install -m 644 copying /output/COPYING.gnugk
