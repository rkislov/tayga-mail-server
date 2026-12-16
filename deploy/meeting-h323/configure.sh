#!/bin/sh
# Generate a closed, inbound-only dialplan. The SIP edge runs in this
# network namespace. The Asterisk configuration is ephemeral.
set -eu
umask 077
dst=${1:-/tmp/tayga-h323}
bind=${TAYGA_H323_BIND-127.0.0.1}
peer=${TAYGA_H323_PEER-127.0.0.2}
numbers=${TAYGA_H323_NUMBERS-7001}

fail() { echo "Invalid H.323 settings: $*" >&2; exit 64; }
check_ip() {
    case "$1" in ''|*[!0-9.]*|.*|*.|*..*) return 1;; esac
    echo "$1" | awk -F. 'NF!=4 || $1<1 || $1>=224 {exit 1}
      { for (i=1;i<=4;i++) if (length($i)>3 || $i>255 || (length($i)>1 && $i~/^0/)) exit 1 }'
}
check_ip "$bind" && check_ip "$peer" && [ "$bind" != "$peer" ] || fail "two different unicast IPv4 addresses required"
case "$numbers" in ''|*[!0-9,]*|,*|*,|*,,*) fail "comma-separated decimal extensions required";; esac
echo "$numbers" | awk -F, 'NF>64 {exit 1}
    {for(i=1;i<=NF;i++) if(length($i)>15 || seen[$i]++)exit 1}' || fail "duplicate or invalid extension"
case "$dst" in /tmp/*) ;; *) fail "use a dedicated directory below /tmp";; esac
case "$dst" in *..*|*[!a-zA-Z0-9_./-]*) fail "unsafe directory";; esac
mkdir -m 700 "$dst"
mkdir "$dst/run" "$dst/db" "$dst/log" "$dst/spool" "$dst/keys" "$dst/data" "$dst/agi"
cat > "$dst/asterisk.conf" <<EOF
[directories]
astetcdir => $dst
astmoddir => /usr/lib/asterisk/modules
astvarlibdir => $dst/data
astdbdir => $dst/db
astkeydir => $dst/keys
astdatadir => /var/lib/asterisk
astagidir => $dst/agi
astspooldir => $dst/spool
astrundir => $dst/run
astlogdir => $dst/log
[options]
nocolor=yes
nofork=yes
live_dangerously=no
EOF
for opt in acl ccss features cel udptl pjproject stasis; do
    : > "$dst/$opt.conf"
done
cat > "$dst/indications.conf" <<'EOF'
[general]
country=ru
[ru]
description=Russia
ringcadence=1000,4000
ring=425/1000,0/4000
busy=425/350,0/350
congestion=425/175,0/175
EOF
printf '[general]\nenable=no\n' > "$dst/cdr.conf"
cat > "$dst/modules.conf" <<'EOF'
[modules]
autoload=no
load=res_timing_timerfd.so
load=res_sorcery_memory.so
load=res_sorcery_config.so
load=res_sorcery_astdb.so
load=res_pjproject.so
require=res_rtp_asterisk.so
load=codec_ulaw.so
load=codec_alaw.so
require=bridge_simple.so
load=res_pjsip.so
load=res_pjsip_authenticator_digest.so
load=res_pjsip_outbound_authenticator_digest.so
load=res_pjsip_session.so
load=res_pjsip_pubsub.so
load=res_pjsip_sdp_rtp.so
load=res_pjsip_caller_id.so
require=chan_pjsip.so
require=chan_ooh323.so
require=pbx_config.so
require=app_dial.so
EOF
cat > "$dst/logger.conf" <<'EOF'
[logfiles]
console = warning,error
EOF
cat > "$dst/rtp.conf" <<'EOF'
[general]
rtpstart=20000
rtpend=20199
strictrtp=yes
icesupport=no
EOF
cat > "$dst/ooh323.conf" <<EOF
[general]
port=1720
bindaddr=$bind
h323id=tayga-edge
gatekeeper=DISABLE
context=reject
gateway=yes
faststart=yes
h245tunneling=yes
disallow=all
allow=alaw
allow=ulaw
directmedia=no
directrtpsetup=no
faxdetect=no
t38support=no
tracelevel=1
rtptimeout=120
logfile=$dst/log/h323.log

[trusted-terminal]
type=user
ip=$peer
rtpmask=^$(echo "$peer"|sed 's/\./[.]/g')$
incominglimit=1
context=meeting
disallow=all
allow=alaw
allow=ulaw
directmedia=no
directrtpsetup=no
EOF
cat > "$dst/pjsip.conf" <<'EOF'
[loopback]
type=transport
protocol=udp
bind=127.0.0.1:5070

[tayga]
type=endpoint
transport=loopback
context=reject
disallow=all
allow=alaw,ulaw
direct_media=no
media_address=127.0.0.1
bind_rtp_to_media_address=yes
allow_transfer=no
allow_subscribe=no
rtp_timeout=120
from_user=h323
aors=tayga

[tayga]
type=aor
contact=sip:127.0.0.1:5068
EOF
cat > "$dst/extensions.conf" <<'EOF'
[general]
static=yes
writeprotect=yes
autofallthrough=yes
[reject]
exten => s,1,Hangup(21)
[meeting]
EOF
echo "$numbers" | tr ',' '\n' | while read -r extension; do
    printf 'exten => %s,1,Dial(PJSIP/%s@tayga,40,i)\n same => n,Hangup()\n' "$extension" "$extension"
done >> "$dst/extensions.conf"
