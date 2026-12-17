#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Run from the repository root with a local Docker Engine. No published ports.
# Default: two CPU workers in the fixture network namespace. An optional
# macOS worker is bound exclusively to host loopback on Docker Desktop.
set -eu
image=${IMAGE:-tayga-h323:check}
out=$(mktemp -d)
mac_pid=
mac_cpu_pid=
cleanup() {
    if [ -n "$mac_cpu_pid" ]; then
        kill "$mac_cpu_pid" 2>/dev/null || true
        wait "$mac_cpu_pid" || true
        tail -n 8 "$out/mac-cpu.log"
    fi
    if [ -n "$mac_pid" ]; then
        kill "$mac_pid" 2>/dev/null || true
        wait "$mac_pid" || true
        tail -n 8 "$out/mac.log"
    fi
    rm -rf "$out"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
arch=$(docker version -f '{{.Server.Arch}}')
if [ -z "${FIXTURE:-}" ]; then
    CGO_ENABLED=0 GOOS=linux GOARCH=$arch go test -c -o "$out/fixture" ./internal/meetinggateway
    FIXTURE="$out/fixture"
fi
# Exercise voice continuity when there are fewer encoder slots than calls.
case "${ENCODER_SLOTS:-}" in
    *[!0-9]*) exit 2 ;;
    "") ;;
    *) [ -z "${NODE_CONFIG_DIR:-}" ] && [ -z "${DISRUPTION:-}" ] && [ "${PROFILE_HD:-}" = mixed ] && [ "${FORCE_TRANSCODE:-0}" = 0 ] && [ "${VOICE:-0}" = 1 ] || exit 2 ;;
esac
# Optional affinity applies only to child workers inside this container.
# A local CPU list has no effect on macOS, the generator or the gateway.
case "${VIDEO_CPUS:-}" in
    *[!0-9,-]*) exit 2 ;;
    "") ;;
    *) [ -z "${NODE_CONFIG_DIR:-}" ] || exit 2 ;;
esac
# Only the disposable container CPU worker can be stopped. No external pool.
case "${DISRUPTION:-}" in
    "") ;;
    slow|outage|audio)
        [ "${DISRUPTION:-}" != outage ] || [ "${MAC_STREAMS:-0}" = 0 ] || exit 2
        [ "${PROFILE_HD:-}" = mixed ] || { [ "$DISRUPTION" = audio ] && [ "${PROFILE_HD:-}" = hybrid ]; } || exit 2
        [ -z "${NODE_CONFIG_DIR:-}" ] && [ "${FORCE_TRANSCODE:-0}" = 0 ] && [ "${VOICE:-0}" = 1 ] || exit 2 ;;
    *) exit 2 ;;
esac
# Only an explicitly supplied pool may use non-local workers.
# The directory contains the test gateway identity and pool.json only.
if [ -n "${NODE_CONFIG_DIR:-}" ]; then
    [ -r "$NODE_CONFIG_DIR/pool.json" ] && [ "${MAC_STREAMS:-0}" = 0 ] || exit 2
    set --
    if [ -n "${RELAY_LIB:-}" ]; then set -- "$@" -v "$RELAY_LIB:/usr/local/lib/tayga-rtp.so:ro"; fi
    if [ -n "${ENDPOINT:-}" ]; then set -- "$@" -v "$ENDPOINT:/usr/local/bin/tayga-h323-video:ro"; fi
    docker run --rm --network bridge --cpus="${CPUS:-9}" --memory=6g --pids-limit=2900 \
        --user "$(id -u):$(id -g)" -v "$NODE_CONFIG_DIR:/run/test:ro" \
        -v "$PWD/deploy/meeting-h323/video:/work:ro" -v "$FIXTURE:/fixture:ro" \
        "$@" -e TAYGA_TEST_PROFILE="${PROFILE_HD:-baseline}" -e TAYGA_TEST_PORTS="${PORTS_HD:-50}" -e TAYGA_TEST_MOTION="${TAYGA_TEST_MOTION:-1}" \
        -e TAYGA_TEST_VOICE="${VOICE:-0}" -e TAYGA_TEST_TEXTURE="${TEXTURE:-0}" -e TAYGA_TEST_FORCE_TRANSCODE="${FORCE_TRANSCODE:-0}" -e TAYGA_TEST_POOL=/run/test/pool.json -e TAYGA_TEST_SECONDS="${SECONDS_HD:-12}" \
        --entrypoint python3 "$image" -Bu /work/test_hd.py /fixture 30
    exit 0
fi
if [ -z "${WORKER:-}" ]; then
    CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -o "$out/worker" ./cmd/tayga-gateway
    WORKER="$out/worker"
fi
umask 077
mkdir "$out/linux"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 1 -subj /CN=isolated-test \
    -keyout "$out/ca.key" -out "$out/linux/ca.pem"
issue() {
    openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj "/CN=$1" \
        -keyout "$2/$1.key" -out "$out/request"
    printf 'subjectAltName=DNS:%s\nextendedKeyUsage=%s\n' "$1" "$3" >"$out/ext"
    openssl x509 -req -CA "$out/linux/ca.pem" -CAkey "$out/ca.key" -CAcreateserial -days 1 \
        -in "$out/request" -out "$2/$1.pem" -extfile "$out/ext"
}
issue gateway.test "$out/linux" clientAuth
nodes=
network=none
ports=${PORTS_HD:-50}
case "$ports" in *[!0-9]*|'') exit 2;; esac
[ "$ports" -ge 2 ] && [ "$ports" -le 50 ] && [ "$((ports%2))" -eq 0 ] || exit 2
mac=${MAC_STREAMS:-0}
if [ "${MAC_SOFTWARE:-0}" = 1 ]; then
    [ "$mac" != 0 ] && [ "${MAC_HEVC_FIRST:-0}" = 1 ] || exit 2
fi
case "$mac" in *[!0-9]*|'') exit 2;; esac
encoders=$ports
if [ "${PROFILE_HD:-baseline}" = hybrid ] && [ "${FORCE_TRANSCODE:-0}" = 0 ]; then
    [ "$ports" = 50 ] || exit 2
    encoders=${HYBRID_CONVERSIONS:-6}
    case "$encoders" in *[!0-9]*|0*|'') exit 2 ;; esac
    [ "$encoders" -le 46 ] && [ "$((encoders%2))" -eq 0 ] || exit 2
fi
if [ -n "${ENCODER_SLOTS:-}" ]; then
    [ "$ENCODER_SLOTS" -gt 0 ] && [ "$ENCODER_SLOTS" -lt "$ports" ] || exit 2
    encoders=$ENCODER_SLOTS
fi
[ "$mac" -le "$encoders" ]
if [ "$mac" -gt 0 ]; then
    [ "$(uname -s)" = Darwin ]
    network=bridge
    ip=$(docker run --rm --entrypoint sh "$image" -c 'getent ahostsv4 host.docker.internal | head -1 | cut -d" " -f1')
    case "$ip" in 10.*|192.168.*|172.*) ;; *) echo "No Docker Desktop host address"; exit 1 ;; esac
    if [ -z "${MAC_WORKER:-}" ]; then
        go build -o "$out/mac-worker" ./cmd/tayga-gateway
        MAC_WORKER="$out/mac-worker"
    fi
    issue apple.test "$out" serverAuth
    case "${MAC_HW_DECODE:-0}" in
        0) hw_decode=false ;;
        1) hw_decode=true ;;
        *) echo "Invalid MAC_HW_DECODE"; exit 2 ;;
    esac
    scale_vt=false
    if [ "${MAC_SCALE_VT:-0}" = 1 ]; then
        [ "$hw_decode" = true ] || { echo "MAC_SCALE_VT requires MAC_HW_DECODE=1"; exit 2; }
        scale_vt=true
    fi
    native_vt=false
    if [ "${MAC_NATIVE_VT:-0}" = 1 ]; then
        [ "$scale_vt" = true ] || { echo "MAC_NATIVE_VT requires MAC_SCALE_VT=1"; exit 2; }
        native_vt=true
    fi
    prefer=
    if [ "${MAC_HEVC_FIRST:-0}" = 1 ]; then prefer='"preferred_output":"h265",'; fi
    cat > "$out/mac.json" <<EOF
{"listen":"127.0.0.1:18445","streams":$mac,"direction":"encode","accelerator":"videotoolbox","hardware_decode":$hw_decode,"hardware_scale_16_9":$scale_vt,"native_videotoolbox":$native_vt,
"video_ffmpeg":"$(command -v ffmpeg)","gateway_name":"gateway.test",
"tls":{"ca_file":"$out/linux/ca.pem","cert_file":"$out/apple.test.pem","key_file":"$out/apple.test.key"}}
EOF
    "$MAC_WORKER" -transcoder "$out/mac.json" >"$out/mac.log" 2>&1 &
    mac_pid=$!
    if [ "${MAC_SOFTWARE:-0}" = 1 ]; then
        case "${DISRUPTION:-}" in ""|audio) ;; *) exit 2 ;; esac
        [ "$mac" -lt "$encoders" ] && [ -z "${VIDEO_CPUS:-}" ] || exit 2
        issue applecpu.test "$out" serverAuth
        cpu_slots=$((encoders-mac))
        cat > "$out/mac-cpu.json" <<EOF
{"listen":"127.0.0.1:18446","streams":$cpu_slots,"direction":"encode","accelerator":"cpu",
"video_ffmpeg":"$(command -v ffmpeg)","gateway_name":"gateway.test",
"tls":{"ca_file":"$out/linux/ca.pem","cert_file":"$out/applecpu.test.pem","key_file":"$out/applecpu.test.key"}}
EOF
        "$MAC_WORKER" -transcoder "$out/mac-cpu.json" >"$out/mac-cpu.log" 2>&1 &
        mac_cpu_pid=$!
    fi
    nodes="{$prefer\"address\":\"$ip:18445\",\"streams\":$mac,\"server_name\":\"apple.test\",\"direction\":\"encode\"},"
    if [ -n "$mac_cpu_pid" ]; then
        nodes="$nodes{\"address\":\"$ip:18446\",\"streams\":$cpu_slots,\"server_name\":\"applecpu.test\",\"direction\":\"encode\",\"preferred_output\":\"h264\"},"
    fi
fi
shared=true
if [ -n "${VIDEO_CPUS:-}" ]; then shared=false; fi
workers="18443 18444"
if [ "${DISRUPTION:-}" = slow ] && [ "$mac" = 0 ]; then workers="$workers 18445"; fi
for port in $workers; do
    issue "node$port.test" "$out/linux" serverAuth
    direction=decode
    streams=$ports
    if [ "$port" != 18443 ]; then
        [ -z "$mac_cpu_pid" ] || continue
        direction=encode
        streams=$((encoders-mac))
        # Provision spare capacity only for the explicit migration test.
        if [ "${DISRUPTION:-}" = slow ]; then streams=$encoders; fi
        if [ "$streams" = 0 ]; then continue; fi
    fi
    cat > "$out/linux/$port.json" <<EOF
{"listen":"127.0.0.1:$port","streams":$streams,"direction":"$direction","shared_host":$shared,
"video_ffmpeg":"/usr/bin/ffmpeg","gateway_name":"gateway.test",
"tls":{"ca_file":"/run/test/ca.pem","cert_file":"/run/test/node$port.test.pem","key_file":"/run/test/node$port.test.key"}}
EOF
    nodes="$nodes{\"address\":\"127.0.0.1:$port\",\"streams\":$streams,\"server_name\":\"node$port.test\",\"direction\":\"$direction\"},"
done
cat > "$out/linux/pool.json" <<EOF
{"direct_h26x":true,"tls":{"ca_file":"/run/test/ca.pem","cert_file":"/run/test/gateway.test.pem","key_file":"/run/test/gateway.test.key"},
"nodes":[${nodes%,}]}
EOF
set --
if [ -n "${RELAY_LIB:-}" ]; then set -- "$@" -v "$RELAY_LIB:/usr/local/lib/tayga-rtp.so:ro"; fi
if [ -n "${ENDPOINT:-}" ]; then set -- "$@" -v "$ENDPOINT:/usr/local/bin/tayga-h323-video:ro"; fi
docker run --rm --network "$network" --cpus="${CPUS:-9}" --memory=6g --pids-limit=2900 \
    --user "$(id -u):$(id -g)" -v "$out/linux:/run/test:ro" \
    -v "$PWD/deploy/meeting-h323/video:/work:ro" -v "$FIXTURE:/fixture:ro" -v "$WORKER:/worker:ro" \
    "$@" -e TAYGA_TEST_HYBRID_CONVERSIONS="$encoders" -e TAYGA_TEST_ENCODER_SLOTS="${ENCODER_SLOTS:-}" -e TAYGA_TEST_VIDEO_CPUS="${VIDEO_CPUS:-}" -e TAYGA_TEST_DISRUPTION="${DISRUPTION:-}" -e TAYGA_TEST_PROFILE="${PROFILE_HD:-baseline}" -e TAYGA_TEST_PORTS="$ports" -e TAYGA_TEST_MOTION="${TAYGA_TEST_MOTION:-1}" -e TAYGA_TEST_VOICE="${VOICE:-0}" -e TAYGA_TEST_TEXTURE="${TEXTURE:-0}" -e TAYGA_TEST_FORCE_TRANSCODE="${FORCE_TRANSCODE:-0}" -e TAYGA_TEST_POOL=/run/test/pool.json -e TAYGA_TEST_SECONDS="${SECONDS_HD:-12}" \
    --entrypoint sh "$image" -ec '
        # Match the scheduling priority of tayga-transcoder.service.
        set -- /usr/bin/nice -n 5 /worker
        if [ -n "$TAYGA_TEST_VIDEO_CPUS" ]; then
            taskset -c "$TAYGA_TEST_VIDEO_CPUS" true
            set -- taskset -c "$TAYGA_TEST_VIDEO_CPUS" "$@"
        fi
        "$@" -transcoder /run/test/18443.json &
        a=$!
        if [ -f /run/test/18444.json ]; then "$@" -transcoder /run/test/18444.json & b=$!; fi
        if [ -n "$TAYGA_TEST_DISRUPTION" ]; then
            export TAYGA_TEST_TRIGGER="$(mktemp -d)/trigger"
        fi
        if [ "$TAYGA_TEST_DISRUPTION" = slow ] || [ "$TAYGA_TEST_DISRUPTION" = outage ]; then
            if [ -f /run/test/18445.json ]; then
                "$@" -transcoder /run/test/18445.json &
                spare=$!
            fi
            (
                while [ ! -f "$TAYGA_TEST_TRIGGER" ]; do sleep .05; done
                if [ "$TAYGA_TEST_DISRUPTION" = slow ]; then
                    for i in 1 2 3 4 5 6 7 8 9 10; do
                        kill -STOP "$b"; sleep .7; kill -CONT "$b"; sleep .08
                    done
                else
                    kill -TERM "$b"; sleep 7
                    exec "$@" -transcoder /run/test/18444.json
                fi
            ) &
            disrupt=$!
        fi
        trap "kill ${disrupt:-} ${spare:-} $a ${b:-} 2>/dev/null || true; kill -CONT ${b:-} 2>/dev/null || true; wait" EXIT
        python3 -Bu /work/test_hd.py /fixture 30
    '
