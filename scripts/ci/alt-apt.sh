# Only for the disposable ALT containers used in linux-packages.yml.
# Retry index and archive downloads together, never a partial RPM transaction.
alt_fetch() {
    timeout 240 apt-get -o Acquire::Retries=2 -o Acquire::http::Timeout=25 update &&
        timeout 300 apt-get -o Acquire::Retries=2 -o Acquire::http::Timeout=25 -d install -y "$@"
}

alt_switch_mirror() {
    # Ignore commented examples. Keep branch, architecture and signature policy.
    if grep -Eqs '^[[:space:]]*rpm[[:space:]][^#]*http://mirror\.yandex\.ru/altlinux' "$1"/sources.list "$1"/sources.list.d/*.list; then
        rewrite='s|http://mirror\.yandex\.ru/altlinux|http://ftp.altlinux.org/pub/distributions/ALTLinux|g'
    else
        rewrite='s|http://ftp\.altlinux\.org/pub/distributions/ALTLinux|http://mirror.yandex.ru/altlinux|g'
    fi
    find "$1" -type f -name '*.list' -exec sed -i "/^[[:space:]]*rpm[[:space:]]/$rewrite" {} +
}

alt_install() {
    # The media check reuses the mirror selected for the main package.
    if ! alt_fetch "$@"; then
        printf '%s\n' 'ALT repository fetch failed. Retrying with the alternate mirror.' >&2
        alt_switch_mirror /etc/apt || return 1
        alt_fetch "$@" || return 1
    fi
    apt-get --no-download install -y "$@"
}
