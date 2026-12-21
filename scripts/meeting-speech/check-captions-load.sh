#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Synthetic tests only. No account, microphone or outside media node.
set -eu
umask 077
: "${TAYGA_TEST_CAPTIONS:?absolute executable path required}"
: "${TAYGA_TEST_SPEECH_MODEL:?absolute GigaAM-v4 model path required}"
: "${TAYGA_TEST_SPEECH_FIXTURES:?synthetic fixtures directory required}"
: "${TAYGA_TEST_TRANSLATIONS:?local translation models directory required}"
: "${TAYGA_TEST_CAPTION_VIEWER:?path to the desktop test executable required}"
: "${TAYGA_TEST_CAPTION_SFU:?path to the SFU test executable required}"
[ -x "$TAYGA_TEST_CAPTION_VIEWER" ] && [ -x "$TAYGA_TEST_CAPTION_SFU" ] || exit 1
export TAYGA_TEST_CAPTION_LOAD=1 TAYGA_TEST_CAPTION_WARM=1
work=$(mktemp -d)
viewer=
cleanup() {
  if [ -n "$viewer" ]; then kill "$viewer" 2>/dev/null || true; fi
  rm -f "$work/frames" "$work/display.log"
  rmdir "$work"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
export TAYGA_TEST_CAPTION_PIPE="$work/frames"
mkfifo -m 600 "$TAYGA_TEST_CAPTION_PIPE"
for clip in goal topic question decision; do
  export TAYGA_TEST_CAPTION_PRIMARY=$clip
  echo "Rendering $clip with three concurrent rooms"
  "$TAYGA_TEST_CAPTION_VIEWER" -test.v -test.run '^TestCaptionRenderClock$' \
    -test.timeout 95s >"$work/display.log" 2>&1 &
  viewer=$!
  "$TAYGA_TEST_CAPTION_SFU" -test.parallel 4 -test.v -test.timeout 75s \
    -test.run '^TestCaptionLanguages$'
  status=0
  wait "$viewer" || status=$?
  viewer=
  cat "$work/display.log"
  [ "$status" -eq 0 ] || exit "$status"
  grep -q '^--- PASS: TestCaptionRenderClock ' "$work/display.log"
done
