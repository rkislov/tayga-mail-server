# Субтитры и стенограмма в «Тайге»

В окне встречи выберите язык субтитров или откройте **Стенограмму**. При первом открытии включится русский язык. В браузере и настольном клиенте панель показывает время реплики от начала обработки, говорящего и последние 500 завершённых реплик. При смене языка новые реплики появятся на выбранном языке. При отключении, отзыве доступа, выходе или переподключении список очищается. Панель не загружает историю предыдущих участников.

Субтитры и перевод работают независимо от записи. Для получения файлов после встречи включите запись с [локальным распознаванием](meeting-speech.md). Предупредите участников, в том числе подключённых через шлюз. Обработка запускается при первом запросе языка. Для неё нужен доступ к общему звуковому каналу. После ухода последнего слушателя процесс завершается.

Для нескольких комнат доступен [режим пакетного распознавания с распределением по узлам](meeting-captions-nodes.md). В нём другие параметры запуска.

## Установка

Используется потоковый обработчик из [Gomon Антона Палгунова](https://altlinux.space/saratovmost/gomon), AGPL-3.0-or-later. Проверенная ревизия исходников из сборки «Тайги» имеет дерево Git `84d469bfef120adcc5c7e4144a2f7af240519527`. Архив исходников доступен в [выпуске 1.4.3](https://github.com/rkislov/tayga-mail-server/releases/tag/v1.4.3). Подготовщик копирует код Gomon и его лицензию в каталог модели. При распространении предоставьте соответствующие исходники и проверьте условия использования весов. Файлы моделей не входят в Git.

Подготовьте Python 3.12 и укажите абсолютные пути в переменных `GOMON` (исходники Gomon), `IMPORT` (локальные веса и архивы переводов) и `SPEECH` (новый каталог установки). Положите в `IMPORT` три файла GigaAM-v4 из [каталога модели](https://cdn.chatwm.opensmodel.sberdevices.ru/GigaAM/v4_rnnt.ckpt) с именами `v4_rnnt.ckpt`, [v4_rnnt_raw_tokenizer.model](https://cdn.chatwm.opensmodel.sberdevices.ru/GigaAM/v4_rnnt_raw_tokenizer.model) и [v4_rnnt_e2e_tokenizer.model](https://cdn.chatwm.opensmodel.sberdevices.ru/GigaAM/v4_rnnt_e2e_tokenizer.model). Для общего микрофона добавьте [веса CAM++](https://github.com/k2-fsa/sherpa-onnx/releases/download/speaker-recongition-models/3dspeaker_speech_campplus_sv_zh_en_16k-common_advanced.onnx) без переименования. Для раздельных микрофонов можно убрать `--shared-mic`.

Для перевода русской речи используйте [RU → EN](https://argos-net.com/v1/translate-ru_en-1_9.argosmodel), [EN → ZH](https://argos-net.com/v1/translate-en_zh-1_9.argosmodel) и [EN → AR](https://argos-net.com/v1/translate-en_ar-1_0.argosmodel). Удалите префикс `translate-` в именах архивов. Подготовщики проверяют SHA-256 исходных весов, кода обработчиков Gomon и архивов перевода. Храните код и веса в каталоге, который служба может только читать.

Новые модели используют беззнаковые 8-битные веса для матричных умножений потокового кодировщика. Это позволяет избежать переполнения промежуточных сумм на x86 с AVX2. Для применения изменения к ранее подготовленным моделям повторите экспорт в новый каталог.

Для обновления создайте новое виртуальное окружение. Установщик проверяет SHA-256 исходников GigaAM, используемых в Gomon. В этой ревизии для ONNX задано ограничение `1.19.*`. Перед сборкой установщик меняет его на `1.22.*` только в метаданных временной копии. Точные версии зависимостей берутся из `requirements-gigaam.txt`. После установки выполняется `pip check`. Скрипт `check-gigaam.py` проверяет обработку синтетического сигнала, экспорт и запуск небольшой модели INT8 без скачивания весов.

```sh
set -eu
: "${GOMON:?}" "${IMPORT:?}" "${SPEECH:?}"
python3.12 -m venv "$SPEECH/env"
py="$SPEECH/env/bin/python"
# На Linux x86_64 без CUDA установите обе CPU-сборки до запуска установщика.
# Зависимости этих сборок установит и проверит install-gigaam.py.
# "$py" -m pip install --no-deps --only-binary=:all: --index-url https://download.pytorch.org/whl/cpu 'torch==2.13.0+cpu' 'torchaudio==2.11.1+cpu'
"$py" -I -B scripts/meeting-speech/install-gigaam.py
"$py" -I -B scripts/meeting-speech/check-gigaam.py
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

Обработчик получает отдельные микрофоны общего канала от адаптера «Тайги» через локальный канал. Состояние GigaAM-v4 и Silero VAD раздельное для каждого микрофона. В режиме локального адаптера на каждую комнату выделяется свой процесс. Резерв входит в общий лимит. При перегрузке каждые 20 мс отбираются до восьми наиболее громких дорожек. Одновременно в обработчике может быть до 64 дорожек с учётом коротких пауз. Для стенограммы хранится до 30 с очереди и не более 2048 фрагментов микрофонов по 20 мс на комнату. При переполнении обработка прерывается с ошибкой. Для субтитров можно заменить промежуточную строку более свежей версией. Завершённые реплики передаются по порядку.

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

## Нагрузочная проверка и WER на русском языке

На локальном стенде можно отдельно проверить допуск комнат, задержку первого текста и ошибки в итоговой стенограмме. [Протокол измерений на Mac](meeting-captions-mac.md) содержит результаты и ограничения. Скрипты используют локальный узел «Тайги», Pion WebRTC, Opus, потоковый обработчик Gomon и программный рендерер Fyne. Внешний транспорт LiveKit, видеопотоки, запись файлов и построение протокола встречи в этот сценарий не входят.

Сначала задайте переменные из предыдущего раздела и соберите два тестовых исполняемых файла. В каталоге `$SPEECH` должны быть актуальный адаптер из этой ветки, окружение Python 3.12 и подготовленные модели. На каждую комнату приходится один участник с микрофоном и подпиской на русский текст. В режиме `default` действует штатное ограничение на четыре обработчика. В режиме `shared` только для теста используется один процесс распознавания с общими весами ONNX и независимыми состояниями GigaAM и Silero VAD. Между ним и узлом работает локальный Unix-сокет. Этот режим не меняет конфигурацию службы.

```sh
export TAYGA_TEST_PYTHON="$SPEECH/env/bin/python" TAYGA_TEST_THREADS=5 GOMAXPROCS=4
export TAYGA_TEST_CAPACITY_ROOMS=250
unset TAYGA_TEST_CAPACITY_CORPUS
bench=scripts/meeting-speech
sh "$bench/check-capacity.sh" default >"$work/default.log" 2>&1
sh "$bench/check-capacity.sh" shared >"$work/shared.log" 2>&1
"$TAYGA_TEST_PYTHON" -I -B "$bench/check-ru-speech.py" --log "$work/shared.log"
```

Запускайте команды по одной. При недопуске, задержке свыше трёх секунд или отсутствии финальной реплики тест вернёт ненулевой код. В синтетическом режиме он также сверяет полную фразу с эталоном. Журнал сохраняет распознанные строки, поэтому используйте только тестовые аудиофайлы. Время подготовки моделей учитывается отдельно. Для сравнения разных нагрузок повторите запуск с `TAYGA_TEST_CAPACITY_ROOMS` от 1 до 250. Сводка JSON считает задержки только для появившихся строк, отдельно показывает число отсутствующих и включает все запрошенные комнаты в расчёт ошибок.

### Независимая проверка на FLEURS

Нужны два файла из [русского тестового раздела Google FLEURS](https://huggingface.co/datasets/google/fleurs/tree/70bb2e84b976b7e960aa89f1c648e09c59f894dd/data/ru_ru). Загрузка требует сети, последующая обработка локальная. Скрипт проверяет SHA-256 обоих файлов до чтения записей и не распаковывает пути из архива на диск.

```sh
base=https://huggingface.co/datasets/google/fleurs/resolve/70bb2e84b976b7e960aa89f1c648e09c59f894dd/data/ru_ru
mkdir -m 700 "$work/fleurs"
/usr/bin/curl -fSL "$base/test.tsv" -o "$work/fleurs/test.tsv"
/usr/bin/curl -fSL "$base/audio/test.tar.gz" -o "$work/fleurs/test.tar.gz"
"$TAYGA_TEST_PYTHON" -I -B "$bench/check-ru-speech.py" --fleurs "$work/fleurs" >"$work/wer.jsonl"
tail -1 "$work/wer.jsonl"
```

Для сравнения с живыми субтитрами скрипт выбирает первые 250 разных файлов длительностью до 10 секунд в порядке архива. Список имён сохраняется в `files.txt`. С ним можно выбрать соответствующие строки из `wer.jsonl`. Группу для сравнения определяют по длительности и порядку в архиве до оценки качества. Файлы PCM и эталоны создаются в новом частном каталоге.

```sh
export TAYGA_TEST_CAPACITY_CORPUS="$work/corpus"
"$TAYGA_TEST_PYTHON" -I -B "$bench/check-ru-speech.py" --fleurs "$work/fleurs" --corpus "$TAYGA_TEST_CAPACITY_CORPUS"
"$TAYGA_TEST_PYTHON" -I -B "$bench/check-ru-speech.py" --onsets "$TAYGA_TEST_CAPACITY_CORPUS"
sh "$bench/check-capacity.sh" shared >"$work/live.log" 2>&1
"$TAYGA_TEST_PYTHON" -I -B "$bench/check-ru-speech.py" --log "$work/live.log" --corpus "$TAYGA_TEST_CAPACITY_CORPUS"
unset TAYGA_TEST_CAPACITY_CORPUS
```

Поле `frame_from_vad` учитывает начало речи по детектору Silero на исходных записях. Для FLEURS сравнивайте итоговое поле `wer` с порогом 10%. Отдельные несовпадения допустимы. В расчёт входят все слова из четвёртого поля TSV. Регистр и знаки препинания игнорируются, «ё» приравнивается к «е», дефис разделяет слова. Если на входе есть речь, а на выходе пусто, все эталонные слова считаются пропущенными. Сумма замен, пропусков и вставок делится на суммарное число эталонных слов. Время считается от общего старта воспроизведения до первого непустого кадра без вычитания начальной тишины. При сравнении независимой проверки и живой нагрузки учитывайте потери Opus, очереди и ограниченное время ожидания.
