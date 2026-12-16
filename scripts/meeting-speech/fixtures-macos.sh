#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
# Synthetic Russian test only. Does not read the microphone or open a network.
set -eu
umask 077
: "${TAYGA_TEST_FFMPEG:?Specify the absolute FFmpeg path}"
: "${TAYGA_TEST_SPEECH_FIXTURES:?Specify a new private fixture directory}"
mkdir -m 700 "$TAYGA_TEST_SPEECH_FIXTURES"
cd "$TAYGA_TEST_SPEECH_FIXTURES"
render() {
  /usr/bin/say -v Milena -r 144 -o "$1.aiff" "$2"
  "$TAYGA_TEST_FFMPEG" -v error -nostdin -i "$1.aiff" -ar 48000 -ac 1 -f s16le "$1.pcm"
}
render goal 'Наша цель проверить качество звука'
render topic 'Обсудим запуск проекта'
render question 'Когда будет готов отчёт'
render decision 'Решили провести проверку в пятницу'
render action 'Ответственный Иван срок до пятницы'
