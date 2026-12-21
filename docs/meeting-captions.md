# Субтитры и стенограмма в «Тайге»

В окне встречи выберите язык субтитров или откройте **Стенограмму**. При первом открытии включится русский язык. В браузере и настольном клиенте панель показывает время реплики от начала обработки, говорящего и последние 500 завершённых реплик. При смене языка новые реплики появятся на выбранном языке. При отключении, отзыве доступа, выходе или переподключении список очищается. Панель не загружает историю предыдущих участников.

Субтитры и перевод работают независимо от записи. Для получения файлов после встречи включите запись с [локальным распознаванием](meeting-speech.md). Предупредите участников, в том числе подключённых через шлюз. Обработка запускается при первом запросе языка. Для неё нужен доступ к общему звуковому каналу. После ухода последнего слушателя процесс завершается.

## Установка

Используется потоковый обработчик из [Gomon Антона Палгунова](https://altlinux.space/saratovmost/gomon), AGPL-3.0-or-later. Проверенная ревизия исходников из сборки «Тайги» имеет дерево Git `84d469bfef120adcc5c7e4144a2f7af240519527`. Архив исходников доступен в [выпуске 1.4.0](https://github.com/rkislov/tayga-mail-server/releases/tag/v1.4.0). Подготовщик копирует код Gomon и его лицензию в каталог модели. При распространении предоставьте соответствующие исходники и проверьте условия использования весов. Файлы моделей не входят в Git.

Подготовьте Python 3.12 и укажите абсолютные пути в переменных `GOMON` (исходники Gomon), `IMPORT` (локальные веса и архивы переводов) и `SPEECH` (новый каталог установки). Положите в `IMPORT` три файла GigaAM-v4 из [каталога модели](https://cdn.chatwm.opensmodel.sberdevices.ru/GigaAM/v4_rnnt.ckpt) с именами `v4_rnnt.ckpt`, [v4_rnnt_raw_tokenizer.model](https://cdn.chatwm.opensmodel.sberdevices.ru/GigaAM/v4_rnnt_raw_tokenizer.model) и [v4_rnnt_e2e_tokenizer.model](https://cdn.chatwm.opensmodel.sberdevices.ru/GigaAM/v4_rnnt_e2e_tokenizer.model). Для общего микрофона добавьте [веса CAM++](https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-recongition-models/3dspeaker_speech_campplus_sv_zh_en_16k-common_advanced.onnx) без переименования. Для раздельных микрофонов можно убрать `--shared-mic`.

Для перевода русской речи используйте [RU → EN](https://argos-net.com/v1/translate-ru_en-1_9.argosmodel), [EN → ZH](https://argos-net.com/v1/translate-en_zh-1_9.argosmodel) и [EN → AR](https://argos-net.com/v1/translate-en_ar-1_0.argosmodel). Удалите префикс `translate-` в именах архивов. Подготовщики проверяют SHA-256 исходных весов, кода обработчиков Gomon и архивов перевода. Храните код и веса в каталоге, который служба может только читать.

```sh
set -eu
: "${GOMON:?}" "${IMPORT:?}" "${SPEECH:?}"
python3.12 -m venv "$SPEECH/env"
py="$SPEECH/env/bin/python"
"$py" -m pip install -r scripts/meeting-speech/requirements-gigaam.txt
"$py" -m pip check
"$py" -I scripts/meeting-speech/prepare-gigaam.py "$GOMON" "$IMPORT" "$SPEECH/asr" --shared-mic
"$py" -I scripts/meeting-speech/prepare-captions.py "$IMPORT" "$SPEECH/translations"
cp scripts/meeting-speech/tayga-captions.py "$SPEECH/"
printf '#!/bin/sh\nexec "%s" -I -B -u -X utf8 "%s" "$@"\n' "$py" "$SPEECH/tayga-captions.py" > "$SPEECH/live"
chmod 755 "$SPEECH/live"
"$SPEECH/live" "$SPEECH/asr" "$SPEECH/translations" ru </dev/null
```

Дождитесь `ready`. Для установки в `/opt/tayga/speech` добавьте к параметрам `tayga-gomon` следующие аргументы.

```text
-caption-engine /opt/tayga/speech/live
-caption-model /opt/tayga/speech/asr
-caption-translations /opt/tayga/speech/translations
-caption-source ru
-caption-rooms 4
-caption-warm 1
```

Обработчик получает отдельные микрофоны общего канала от адаптера «Тайги» через локальный канал. Состояние GigaAM-v4 и Silero VAD раздельное для каждого микрофона. На один узел и комнату выделяется один процесс. Резерв входит в общий лимит. При перегрузке каждые 20 мс отбираются до восьми наиболее громких дорожек. Одновременно в обработчике может быть до 64 дорожек с учётом коротких пауз. Устаревший звук отбрасывается через 1,5 с. В перегруженной комнате возможны пропуски.

Перевод выполняется после распознавания. Китайский и арабский используют английский как промежуточный язык. Настройка `-caption-source en` требует дополнительной модели EN → RU. Клиенты получают только выбранный вариант по `tayga-captions-v1`. При отключённом сервисе функция скрыта. Проверяйте время холодного старта отдельно от задержки уже прогретой модели.

## Проверка на Mac

Создайте тестовые реплики по [инструкции для записи](meeting-speech.md). На Mac из корня проекта выполните команды ниже.

```sh
export TAYGA_TEST_CAPTIONS="$SPEECH/live" TAYGA_TEST_TRANSLATIONS="$SPEECH/translations"
export TAYGA_TEST_SPEECH_MODEL="$SPEECH/asr"
python3 -I -B scripts/meeting-speech/test_captions.py
TAYGA_TEST_CAPTION_LOAD=1 TAYGA_TEST_CAPTION_WARM=1 go test -parallel=4 -count=1 -v -run '^TestCaptionLanguages$' ./internal/mediaserver
work=$(mktemp -d)
export TAYGA_TEST_CAPTION_VIEWER="$work/desk.test" TAYGA_TEST_CAPTION_SFU="$work/sfu.test"
go test -c -o "$TAYGA_TEST_CAPTION_SFU" ./internal/mediaserver
(cd desktop && go test -c -o "$TAYGA_TEST_CAPTION_VIEWER" .)
sh scripts/meeting-speech/check-captions-load.sh
```

Для отдельной проверки пятиминутного интервала запустите в одной комнате `TAYGA_TEST_LIVE_SUMMARY=llama3.1:8b go test -timeout 8m -count=1 -v -run '^TestCaptionLanguages$' ./internal/mediaserver` с запущенным локальным Ollama.
