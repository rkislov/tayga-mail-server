#!/bin/sh
# Linux only. Exercise the repository switch without network, root or real apt.
set -eu
. "$(dirname "$0")/alt-apt.sh"
sandbox=$(mktemp -d)
trap 'rm -rf "$sandbox"' EXIT
mkdir "$sandbox/sources.list.d"
sources="$sandbox/sources.list.d/alt.list"
cat > "$sources" <<'LIST'
rpm [p11] http://ftp.altlinux.org/pub/distributions/ALTLinux p11/branch/aarch64 classic
#rpm [p11] http://download.basealt.ru/pub/distributions/ALTLinux p11/branch/aarch64 classic
LIST
cp "$sources" "$sandbox/original"
alt_switch_mirror "$sandbox"
grep -Fxq 'rpm [p11] http://download.basealt.ru/pub/distributions/ALTLinux p11/branch/aarch64 classic' "$sources"
grep -Fxq '#rpm [p11] http://download.basealt.ru/pub/distributions/ALTLinux p11/branch/aarch64 classic' "$sources"
alt_switch_mirror "$sandbox"
cmp "$sandbox/original" "$sources"

# Isolate the retry logic. No call to the actual system package manager.
alt_switch_mirror() { echo switch >> "$sandbox/steps"; }
alt_fetch() {
    echo "fetch ${alt_index_timeout:-240}" >> "$sandbox/steps"
    [ "$failure" = install ] || { [ "$failure" = first ] && grep -q switch "$sandbox/steps"; }
}
cat > "$sandbox/apt-get" <<'STUB'
#!/bin/sh
echo "$*" >> "$sandbox/steps"
[ "$failure" != install ]
STUB
chmod +x "$sandbox/apt-get"
export sandbox failure PATH="$sandbox:$PATH"
failure=first
alt_install /packages/tayga-local.rpm curl
test "$(cat "$sandbox/steps")" = "$(printf '%s\n' 'fetch 240' switch 'fetch 540' '--no-download install -y /packages/tayga-local.rpm curl')"
: > "$sandbox/steps"
failure=both
if alt_install /packages/tayga-local.rpm; then exit 1; fi
test "$(cat "$sandbox/steps")" = "$(printf '%s\n' 'fetch 240' switch 'fetch 540')"
: > "$sandbox/steps"
failure=install
if alt_install /packages/tayga-local.rpm; then exit 1; fi
test "$(cat "$sandbox/steps")" = "$(printf '%s\n' 'fetch 240' '--no-download install -y /packages/tayga-local.rpm')"
