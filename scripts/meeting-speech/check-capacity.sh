#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Run only against the loopback test node. No account or real microphone.
set -eu
umask 077
: "${TAYGA_TEST_CAPTIONS:?absolute adapter executable}"
: "${TAYGA_TEST_SPEECH_MODEL:?absolute GigaAM-v4 directory}"
if [ -z "${TAYGA_TEST_CAPACITY_CORPUS:-}" ]; then
  : "${TAYGA_TEST_SPEECH_FIXTURES:?fixtures-macos.sh output}"
fi
: "${TAYGA_TEST_TRANSLATIONS:?local translation models}"
: "${TAYGA_TEST_CAPTION_VIEWER:?desktop test executable}"
: "${TAYGA_TEST_CAPTION_SFU:?mediaserver test executable}"
: "${TAYGA_TEST_CAPACITY_ROOMS:=250}"
export TAYGA_TEST_CAPACITY_ROOMS
work=$(mktemp -d /tmp/tayga-ru.XXXXXXXX)
viewer=
worker=
cleanup() {
  for pid in "$viewer" "$worker"; do
    if [ -n "$pid" ]; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  for name in frames asr worker.log desktop.log node.log; do
    if [ -e "$work/$name" ]; then unlink "$work/$name"; fi
  done
  rmdir "$work"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
unset TAYGA_TEST_SHARED_ASR TAYGA_GOMON_MEDIA_URL TAYGA_GOMON_MEDIA_TOKEN
case "${1:-default}" in
  default) ;;
  shared)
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
  *) echo "expected default or shared" >&2; exit 2 ;;
esac
export TAYGA_TEST_CAPTION_PIPE="$work/frames"
mkfifo -m 600 "$TAYGA_TEST_CAPTION_PIPE"
"$TAYGA_TEST_CAPTION_VIEWER" -test.v -test.timeout 175s -test.run '^TestCaptionCapacityFrames$' >"$work/desktop.log" 2>&1 &
viewer=$!
status=0
"$TAYGA_TEST_CAPTION_SFU" -test.v -test.timeout 160s -test.run '^TestCaptionCapacity$' >"$work/node.log" 2>&1 || status=$?
cat "$work/node.log"
if ! grep -q '^--- PASS: TestCaptionCapacity ' "$work/node.log"; then status=1; fi
if ! grep -q 'requested=' "$work/node.log"; then kill "$viewer" 2>/dev/null || true; fi
wait "$viewer" || status=$?
viewer=
cat "$work/desktop.log"
if [ -n "$worker" ]; then cat "$work/worker.log"; fi
grep -q '^--- PASS: TestCaptionCapacityFrames ' "$work/desktop.log" || exit 1
exit "$status"
