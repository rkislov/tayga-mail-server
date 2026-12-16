#!/bin/sh
# Compile just the optional driver. The ABI and source MUST match the runtime.
set -eu
version=22.9.0
sha=a8160b7044beedbcd1f0374a9e49aab7ed2b13d3475605f3dfa1deaed98fd959fc7c6e211b7da66ec7a15e6d7e092d7a8050f4635f934bd81d6cbb7518771681
apk --no-network info -e "asterisk-dev=$version-r0" >/dev/null
dir=$(mktemp -d)
dest=$PWD/chan_ooh323.so
cd "$dir"
if [ "$#" = 0 ]; then
    wget -q "https://downloads.asterisk.org/pub/telephony/asterisk/releases/asterisk-$version.tar.gz" -O source.tar.gz
else
    ln -s "$1" source.tar.gz
fi
printf '%s  source.tar.gz\n' "$sha" | sha512sum -c -
tar -xzf source.tar.gz "asterisk-$version/addons"
cd "asterisk-$version/addons"
# In this profile a user with an explicit source IP must never match by
# caller-supplied H.323 name alone. Fail the build on a source mismatch.
test "$(grep -Fc 'if (name && !strcmp(user->name, name))' chan_ooh323.c)" = 1
sed -i 's/if (name \&\& !strcmp(user->name, name))/if (!user->mUseIP \&\& name \&\& !strcmp(user->name, name))/' chan_ooh323.c
grep -Fq 'if (!user->mUseIP && name && !strcmp(user->name, name))' chan_ooh323.c
# OO H.323 has no SDP m-line. Seed the static G.711 mappings which
# res_rtp_asterisk now expects on the outbound RTP path.
test "$(grep -Fc 'ast_rtp_instance_set_qos(p->rtp, gTOS, 0, "ooh323-rtp");' chan_ooh323.c)" = 1
sed -i '/ast_rtp_instance_set_qos(p->rtp, gTOS, 0, "ooh323-rtp");/a\
    ast_rtp_codecs_payloads_set_m_type(ast_rtp_instance_get_codecs(p->rtp), p->rtp, 0);\
    ast_rtp_codecs_payloads_set_m_type(ast_rtp_instance_get_codecs(p->rtp), p->rtp, 8);' chan_ooh323.c
cc -std=gnu11 -O2 -fPIC -shared -pthread -D_GNU_SOURCE -D_REENTRANT \
    '-DAST_MODULE="chan_ooh323"' -DAST_MODULE_SELF_SYM=__internal_chan_ooh323_self \
    -Iooh323c/src -Iooh323c/src/h323 -I/usr/include/libxml2 \
    -Wl,-z,relro,-z,now -o "$dest" chan_ooh323.c ooh323cDriver.c \
    ooh323c/src/*.c ooh323c/src/h323/*.c -lm
