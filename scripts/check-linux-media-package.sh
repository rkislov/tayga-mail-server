#!/bin/sh
# Run only in a disposable Linux container/VM after the main package check.
set -eux
package=$1
family=$2
export DEBIAN_FRONTEND=noninteractive
install_package() {
    case "$family" in
        deb) apt-get -o Acquire::Retries=3 -o Acquire::http::Timeout=30 install -y --no-install-recommends "$package" openssl ;;
        alt)
            . "$(dirname "$0")/ci/alt-apt.sh"
            alt_install "$package" openssl
            ;;
        rpm) timeout 300 dnf --setopt=timeout=30 --setopt=retries=3 install -y "$package" openssl ;;
        *) exit 2 ;;
    esac
}
install_package
/usr/bin/tayga-gomon -version
speech=/usr/share/tayga-gomon/scripts/meeting-speech
for file in install-gigaam.py requirements-gigaam.txt check-gigaam.py check-captions-load.sh \
            prepare-gigaam.py prepare-captions.py tayga-captions.py tayga-speech-node.py \
            export-minutes-ru.py minutes-ru.py minutes-ru.tsv; do
    test -s "$speech/$file"
done
check_docs() {
    test -s "$1/meeting-speech.md"
    test -s "$1/meeting-captions.md"
}
docs=/usr/share/doc/tayga-gomon
if [ "$family" = deb ]; then
    # Minimal images can exclude /usr/share/doc via dpkg path-exclude.
    # Inspect the actual package without modifying the image's dpkg policy.
    (
        unpacked=$(mktemp -d)
        trap 'rm -rf "$unpacked"' EXIT
        dpkg-deb -x "$package" "$unpacked"
        check_docs "$unpacked$docs"
    )
else
    check_docs "$docs"
fi
getent passwd tayga-gomon
test "$(stat -c %a /etc/tayga-gomon)" = 750
test "$(stat -c %G /etc/tayga-gomon)" = tayga-gomon
systemd-analyze verify /usr/lib/systemd/system/tayga-gomon.service
if [ -d /run/systemd/system ] && systemctl is-active --quiet tayga-gomon.service; then
    echo 'Fresh media installation unexpectedly started service'; exit 1
fi
# Use a CA and a server-only leaf rather than trusting a CA certificate as the
# HTTPS endpoint. New OpenSSL/curl policies enforce certificate purposes.
# Specify every CA extension explicitly: distro openssl.cnf defaults differ,
# and OpenSSL 1.1 does not synthesize the same key identifiers as OpenSSL 3.
cat > /tmp/tayga-gomon-ca.cnf <<EOF
[req]
distinguished_name=dn
x509_extensions=ca
prompt=no
[dn]
CN=Tayga package fixture CA
[ca]
basicConstraints=critical,CA:TRUE
keyUsage=critical,keyCertSign,cRLSign
subjectKeyIdentifier=hash
authorityKeyIdentifier=keyid:always
EOF
openssl req -x509 -newkey rsa:3072 -nodes -sha256 -days 2 \
    -config /tmp/tayga-gomon-ca.cnf \
    -keyout /tmp/tayga-gomon-ca.key -out /tmp/tayga-gomon-ca.crt
openssl req -new -newkey rsa:3072 -nodes -subj '/CN=localhost' \
    -keyout /etc/tayga-gomon/tls.key -out /tmp/tayga-gomon-leaf.csr
cat > /tmp/tayga-gomon-leaf.ext <<EOF
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectKeyIdentifier=hash
authorityKeyIdentifier=keyid:always
subjectAltName=IP:127.0.0.1
EOF
openssl x509 -req -in /tmp/tayga-gomon-leaf.csr -CA /tmp/tayga-gomon-ca.crt \
    -CAkey /tmp/tayga-gomon-ca.key -CAcreateserial -days 1 \
    -extfile /tmp/tayga-gomon-leaf.ext -out /etc/tayga-gomon/tls.crt
openssl verify -purpose sslserver -CAfile /tmp/tayga-gomon-ca.crt /etc/tayga-gomon/tls.crt
token=package-fixture-media-token-0123456789
cat > /etc/tayga-gomon/media.env <<EOF
TAYGA_MEDIA_TOKEN=$token
TAYGA_GOMON_MEDIA_URL=http://127.0.0.1:16890
TAYGA_GOMON_MEDIA_TOKEN=package-fixture-gomon-media-token-0123456789
TAYGA_MEDIA_CONTROL_LISTEN=127.0.0.1:19444
TAYGA_MEDIA_WEBRTC_LISTEN=127.0.0.1:19445
TAYGA_MEDIA_CAPACITY=32
EOF
chown root:tayga-gomon /etc/tayga-gomon/media.env /etc/tayga-gomon/tls.key /etc/tayga-gomon/tls.crt
chmod 0640 /etc/tayga-gomon/media.env /etc/tayga-gomon/tls.key /etc/tayga-gomon/tls.crt
if [ -d /run/systemd/system ]; then
    systemctl start tayga-gomon.service
    trap 'systemctl stop tayga-gomon.service' EXIT
else
    export TAYGA_MEDIA_TOKEN=$token TAYGA_GOMON_MEDIA_URL=http://127.0.0.1:16890 TAYGA_GOMON_MEDIA_TOKEN=package-fixture-gomon-media-token-0123456789
    su -s /bin/sh tayga-gomon -c 'exec /usr/bin/tayga-gomon -control-listen 127.0.0.1:19444 -media-listen 127.0.0.1:19445 -capacity 32 -cert /etc/tayga-gomon/tls.crt -key /etc/tayga-gomon/tls.key' > /tmp/tayga-gomon-package-test.out 2>&1 &
    runner=$!
    trap 'kill "$runner" 2>/dev/null || true' EXIT
fi
ready=false
for attempt in $(seq 1 30); do
    if curl --cacert /tmp/tayga-gomon-ca.crt -fsS -H "Authorization: Bearer $token" https://127.0.0.1:19444/healthz > /tmp/tayga-gomon-health.json; then
        ready=true; break
    fi
    sleep 1
done
if [ "$ready" != true ]; then cat /tmp/tayga-gomon-package-test.out 2>/dev/null || journalctl -u tayga-gomon.service --no-pager; exit 1; fi
grep -q '"ready":true' /tmp/tayga-gomon-health.json
test "$(curl --cacert /tmp/tayga-gomon-ca.crt -s -o /dev/null -w '%{http_code}' https://127.0.0.1:19444/healthz)" = 401
pid=$(pgrep -u tayga-gomon -x tayga-gomon)
if [ ! -d /run/systemd/system ]; then
    kill -TERM "$pid"
    wait "$runner"
    trap - EXIT
fi
before=$(sha256sum /etc/tayga-gomon/media.env /etc/tayga-gomon/tls.key)
case "$family" in
    deb) dpkg -i "$package" ;;
    alt|rpm) rpm -Uvh --replacepkgs "$package" ;;
esac
test "$before" = "$(sha256sum /etc/tayga-gomon/media.env /etc/tayga-gomon/tls.key)"
if [ -d /run/systemd/system ]; then
    systemctl is-active --quiet tayga-gomon.service
    test "$(systemctl show -p MainPID --value tayga-gomon.service)" != "$pid"
    systemctl stop tayga-gomon.service
    trap - EXIT
fi
case "$family" in
    deb) dpkg --remove tayga-gomon ;;
    alt|rpm) rpm -e tayga-gomon ;;
esac
test -r /etc/tayga-gomon/tls.key
test -r /etc/tayga-gomon/media.env
getent passwd tayga-gomon >/dev/null
printf '%s\n' 'PASS: media native package, service account, verified TLS health, authentication, upgrade, removal and retained credentials.'
