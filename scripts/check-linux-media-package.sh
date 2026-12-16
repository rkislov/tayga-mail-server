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
/usr/bin/tayga-media -version
getent passwd tayga-media
test "$(stat -c %a /etc/tayga-media)" = 750
test "$(stat -c %G /etc/tayga-media)" = tayga-media
systemd-analyze verify /usr/lib/systemd/system/tayga-media.service
if [ -d /run/systemd/system ] && systemctl is-active --quiet tayga-media.service; then
    echo 'Fresh media installation unexpectedly started service'; exit 1
fi
# Use a CA and a server-only leaf rather than trusting a CA certificate as the
# HTTPS endpoint. New OpenSSL/curl policies enforce certificate purposes.
# Specify every CA extension explicitly: distro openssl.cnf defaults differ,
# and OpenSSL 1.1 does not synthesize the same key identifiers as OpenSSL 3.
cat > /tmp/tayga-media-ca.cnf <<EOF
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
    -config /tmp/tayga-media-ca.cnf \
    -keyout /tmp/tayga-media-ca.key -out /tmp/tayga-media-ca.crt
openssl req -new -newkey rsa:3072 -nodes -subj '/CN=localhost' \
    -keyout /etc/tayga-media/tls.key -out /tmp/tayga-media-leaf.csr
cat > /tmp/tayga-media-leaf.ext <<EOF
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectKeyIdentifier=hash
authorityKeyIdentifier=keyid:always
subjectAltName=IP:127.0.0.1
EOF
openssl x509 -req -in /tmp/tayga-media-leaf.csr -CA /tmp/tayga-media-ca.crt \
    -CAkey /tmp/tayga-media-ca.key -CAcreateserial -days 1 \
    -extfile /tmp/tayga-media-leaf.ext -out /etc/tayga-media/tls.crt
openssl verify -purpose sslserver -CAfile /tmp/tayga-media-ca.crt /etc/tayga-media/tls.crt
token=package-fixture-media-token-0123456789
cat > /etc/tayga-media/media.env <<EOF
TAYGA_MEDIA_TOKEN=$token
TAYGA_MEDIA_CONTROL_LISTEN=127.0.0.1:19444
TAYGA_MEDIA_WEBRTC_LISTEN=127.0.0.1:19445
TAYGA_MEDIA_CAPACITY=32
EOF
chown root:tayga-media /etc/tayga-media/media.env /etc/tayga-media/tls.key /etc/tayga-media/tls.crt
chmod 0640 /etc/tayga-media/media.env /etc/tayga-media/tls.key /etc/tayga-media/tls.crt
if [ -d /run/systemd/system ]; then
    systemctl start tayga-media.service
    trap 'systemctl stop tayga-media.service' EXIT
else
    export TAYGA_MEDIA_TOKEN=$token
    su -s /bin/sh tayga-media -c 'exec /usr/bin/tayga-media -control-listen 127.0.0.1:19444 -media-listen 127.0.0.1:19445 -capacity 32 -cert /etc/tayga-media/tls.crt -key /etc/tayga-media/tls.key' > /tmp/tayga-media-package-test.out 2>&1 &
    runner=$!
    trap 'kill "$runner" 2>/dev/null || true' EXIT
fi
ready=false
for attempt in $(seq 1 30); do
    if curl --cacert /tmp/tayga-media-ca.crt -fsS -H "Authorization: Bearer $token" https://127.0.0.1:19444/healthz > /tmp/tayga-media-health.json; then
        ready=true; break
    fi
    sleep 1
done
if [ "$ready" != true ]; then cat /tmp/tayga-media-package-test.out 2>/dev/null || journalctl -u tayga-media.service --no-pager; exit 1; fi
grep -q '"ready":true' /tmp/tayga-media-health.json
test "$(curl --cacert /tmp/tayga-media-ca.crt -s -o /dev/null -w '%{http_code}' https://127.0.0.1:19444/healthz)" = 401
pid=$(pgrep -u tayga-media -x tayga-media)
if [ ! -d /run/systemd/system ]; then
    kill -TERM "$pid"
    wait "$runner"
    trap - EXIT
fi
before=$(sha256sum /etc/tayga-media/media.env /etc/tayga-media/tls.key)
case "$family" in
    deb) dpkg -i "$package" ;;
    alt|rpm) rpm -Uvh --replacepkgs "$package" ;;
esac
test "$before" = "$(sha256sum /etc/tayga-media/media.env /etc/tayga-media/tls.key)"
if [ -d /run/systemd/system ]; then
    systemctl is-active --quiet tayga-media.service
    test "$(systemctl show -p MainPID --value tayga-media.service)" != "$pid"
    systemctl stop tayga-media.service
    trap - EXIT
fi
case "$family" in
    deb) dpkg --remove tayga-media ;;
    alt|rpm) rpm -e tayga-media ;;
esac
test -r /etc/tayga-media/tls.key
test -r /etc/tayga-media/media.env
getent passwd tayga-media >/dev/null
printf '%s\n' 'PASS: media native package, service account, verified TLS health, authentication, upgrade, removal and retained credentials.'
