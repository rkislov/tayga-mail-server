#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Run only against the loopback test node. No account or real microphone.
set -eu
umask 077
if [ "${1:-default}" != nodes ]; then
  : "${TAYGA_TEST_CAPTIONS:?absolute adapter executable}"
  : "${TAYGA_TEST_SPEECH_MODEL:?absolute GigaAM-v4 directory}"
  : "${TAYGA_TEST_TRANSLATIONS:?local translation models}"
fi
if [ -z "${TAYGA_TEST_CAPACITY_CORPUS:-}" ]; then
  : "${TAYGA_TEST_SPEECH_FIXTURES:?fixtures-macos.sh output}"
fi
: "${TAYGA_TEST_CAPTION_VIEWER:?desktop test executable}"
: "${TAYGA_TEST_CAPTION_SFU:?mediaserver test executable}"
: "${TAYGA_TEST_CAPACITY_ROOMS:=250}"
export TAYGA_TEST_CAPACITY_ROOMS
work=$(mktemp -d /tmp/tayga-ru.XXXXXXXX)
viewer=
worker=
cleanup() {
  for pid in $viewer "$worker"; do
    if [ -n "$pid" ]; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  for file in "$work"/frames.* "$work"/desktop.*; do
    if [ -e "$file" ]; then unlink "$file"; fi
  done
  for name in asr worker.log node.log; do
    if [ -e "$work/$name" ]; then unlink "$work/$name"; fi
  done
  rmdir "$work"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
unset TAYGA_TEST_SHARED_ASR TAYGA_GOMON_MEDIA_URL TAYGA_GOMON_MEDIA_TOKEN
case "${1:-default}" in
  default) unset TAYGA_TEST_CAPTION_NODES ;;
  nodes) : "${TAYGA_TEST_CAPTION_NODES:?list of local node sockets}" ;;
  shared)
    unset TAYGA_TEST_CAPTION_NODES
    export TAYGA_TEST_SHARED_ASR="$work/asr"
    : > "$work/worker.log"
    "${TAYGA_TEST_PYTHON:?Python with GigaAM}" -I -B -u "$(dirname "$0")/check-ru-speech.py" \
      --socket "$work/asr" --threads "${TAYGA_TEST_THREADS:-5}" >"$work/worker.log" 2>&1 &
    worker=$!
    attempts=0
    until grep -q '^ready$' "$work/worker.log"; do
      attempts=$((attempts+1))
      if [ "$attempts" -gt 300 ] || ! kill -0 "$worker" 2>/dev/null; then
        cat "$work/worker.log"
        exit 1
      fi
      sleep 0.1
    done ;;
  *) echo "expected default, shared or nodes" >&2; exit 2 ;;
esac
export TAYGA_TEST_CAPTION_PIPE="$work/frames"
export TAYGA_TEST_CAPTION_VIEWERS="${TAYGA_TEST_CAPTION_VIEWERS:-1}"
case "$TAYGA_TEST_CAPTION_VIEWERS" in
  [1-8]) ;;
  *) exit 2 ;;
esac
viewer_timeout=175s
node_timeout=160s
if [ -n "${TAYGA_TEST_CONTINUOUS:-}" ]; then
  viewer_timeout=1100s
  node_timeout=1080s
fi
i=0
while [ "$i" -lt "$TAYGA_TEST_CAPTION_VIEWERS" ]; do
  mkfifo -m 600 "$work/frames.$i"
  TAYGA_TEST_VIEW_INDEX="$i" "$TAYGA_TEST_CAPTION_VIEWER" -test.v -test.timeout "$viewer_timeout" -test.run '^TestCaptionCapacityFrames$' >"$work/desktop.$i" 2>&1 &
  viewer="$viewer $!"
  i=$((i+1))
done
status=0
"$TAYGA_TEST_CAPTION_SFU" -test.v -test.timeout "$node_timeout" -test.run '^TestCaptionCapacity$' >"$work/node.log" 2>&1 || status=$?
cat "$work/node.log"
if ! grep -q '^--- PASS: TestCaptionCapacity ' "$work/node.log"; then status=1; fi
for pid in $viewer; do
  if ! grep -q 'requested=' "$work/node.log"; then kill "$pid" 2>/dev/null || true; fi
  wait "$pid" || status=$?
done
viewer=
for file in "$work"/desktop.*; do
  cat "$file"
  grep -q '^--- PASS: TestCaptionCapacityFrames ' "$file" || status=1
done
if [ -n "$worker" ]; then cat "$work/worker.log"; fi
exit "$status"
