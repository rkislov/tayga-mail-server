#!/bin/sh
set -eu
umask 077
dir=$(mktemp -d /tmp/tayga-h323.XXXXXX)/pbx
sh "$(dirname "$0")/configure.sh" "$dir"
cd "$dir"
exec asterisk -f -n -C "$dir/asterisk.conf"
