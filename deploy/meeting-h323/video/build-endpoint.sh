#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
set -eu
export PTLIBDIR="$PWD/ptlib" OPENH323DIR="$PWD/h323plus"
# H323Plus 1.29.1 only looks up generic codecs by the standard OID tag.
# Also dispatch H.245 UUID video capabilities via the codec's IsMatch().
# The pinned sources are checked by build-stack.sh before modification.
file="$OPENH323DIR/src/h323caps.cxx"
if ! grep -q 'id.GetTag() == H245_CapabilityIdentifier::e_uuid' "$file"; then
    sed -i '/const H245_CapabilityIdentifier \& id = gen.m_capabilityIdentifier;/a\
    if (mainType == H323Capability::e_Video \&\& id.GetTag() == H245_CapabilityIdentifier::e_uuid) {\
        for (PINDEX i = 0; i < table.GetSize(); ++i) {\
            H323Capability \& c = table[i];\
            if (c.GetMainType() == mainType \&\& c.GetSubType() == subTypePDU.GetTag() \&\& c.IsMatch(subTypePDU))\
                return \&c;\
        }\
        return NULL;\
    }' "$file"
    grep -q 'id.GetTag() == H245_CapabilityIdentifier::e_uuid' "$file"
fi
make -C "$OPENH323DIR" -j2 HAS_PLUGINS=1 optnoshared
cd endpoint
make -j"${JOBS:-2}" HAS_PLUGINS=1 optnoshared
program=$(find . -type f -name tayga-h323-video -print -quit)
test -n "$program"
install -s -m 755 "$program" /usr/local/bin/tayga-h323-video
ldd /usr/local/bin/tayga-h323-video
