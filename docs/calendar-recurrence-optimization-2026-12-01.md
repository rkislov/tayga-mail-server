# ActiveSync: общий разбор iCalendar и повторений

1 декабря 2026. Этап после [пакетного чтения вложений](calendar-batch-optimization-2026-12-01.md). Правки поверх TMS 1.3.12-rc.1 и предыдущих неопубликованных оптимизаций; production не обновлялся.

## Основание и изменения

В alloc_space-профиле SQLite-календаря на 1000 событий (описания около 4 КиБ, 10% RRULE) calendarRecurrenceXML занимал около 22,48% накопительных выделений, davTextProperty — 16,42%. Внутренние узлы профиля пересекаются: эти доли нельзя складывать с их дочерними функциями. Профиль включает setup и служит для выбора участка, а не для расчёта RAM ВМ. CPU-профиль macOS содержит много времени runtime/syscalls; коэффициенты ускорения ниже получены из benchmark, не из CPU sampling.

- calutil.DecodeICS возвращает разобранное дерево и основные поля. ActiveSync использует одно дерево события для обычных полей, RRULE, timezone и исключений. ParseICS сохраняет прежний tolerant line fallback и nil error для минимального/повреждённого текста; новый структурный путь обрабатывает decoder error отдельно, как прежний recurrence-путь.
- readCalendarComponentPattern работает с уже разобранным master/DTSTART. ReadRecurrenceCalendar и RecurrenceExceptionsCalendar используют тот же валидатор, что строковые функции, без повторного декодирования. Проверки UID, числа masters, RECURRENCE-ID, RANGE, типов дат и лимитов не удалены.
- Дерево принадлежит одному запросу/событию. Валидатор по-прежнему добавляет стабильные projection defaults (VERSION, PRODID, отсутствующий DTSTAMP) только в это временное дерево. Основные поля извлекаются до нормализации, текстовые свойства читаются из исходного текста. Хранилище не переписывается.
- Meeting использует один unfoldICS вместо нескольких полных проходов с копированием. Поиск сохраняет первый текстовый match, пустые значения, регистр, параметры, вложенные компоненты и прежнее экранирование. Общий неизменяемый strings.Replacer переиспользуется конкурентно; кэш событий или прав не добавлен.

Прежние строковые API сохранены. Отдельные исключения ещё сериализуются/разбираются при подготовке occurrence и wire-фрагментов. Timezone lookup/правила, Go-ical Text/TextList и сложные XML-фрагменты остаются затратными. Инкрементальная модель Ping не реализована: календарь по-прежнему обходится полностью. SQL, миграции, SyncKey и форматы хешей на этом этапе не менялись.

## Парный полный снимок: 10% RRULE

Apple M4, macOS arm64, Go 1.26.10, GOMAXPROCS=4; SQLite/PostgreSQL 16 loopback. Один календарь, 1 либо 1000 событий; примерно 4 КиБ описания, каждое десятое событие имеет RRULE DAILY/COUNT=3 (единственное событие малого случая также повторяющееся). UTC, ActiveSync 16.1, текстовое тело до 32768 байт. Signing настроен, реальных файлов нет. До — предыдущий этап с пакетными вложениями и повторным recurrence decode; после — текущие изменения.

Отдельные before/after test binaries, последовательные прогоны benchtime=1s, count=3; медианы трёх средних значений. Перед каждым полным прогоном VACUUM ANALYZE только изолированной тестовой БД.

- sqlite, 1 событий: 0.143 → 0.124 мс/оп; 0.186 → 0.091 МиБ выделений/оп.
- sqlite, 1000 событий: 59.432 → 52.439 мс/оп; 117.084 → 77.262 МиБ выделений/оп.
- postgres, 1 событий: 0.727 → 0.706 мс/оп; 0.192 → 0.097 МиБ выделений/оп.
- postgres, 1000 событий: 67.231 → 60.570 мс/оп; 117.249 → 77.427 МиБ выделений/оп.

Для PostgreSQL/1000 это около 10% времени и 34% выделений меньше. Результат малого PostgreSQL-календаря отличается на несколько процентов; такой короткий тест не подтверждает устойчивое ускорение этого случая. B/op — суммарные выделения за операцию, не RSS, не постоянно занятая память и не требуемая RAM ВМ. Мс/оп — среднее benchmark, не клиентский p95 и не длительность долгоживущего Ping.

## Все 1000 событий повторяются

BenchmarkCalendarRecurringSnapshot: одна и та же заполненная схема для двух путей. Previous использует замороженные visitor/recurrence/meeting из предыдущего этапа; orchestration, resolveCollection, чтение БД, preferences и потоковый SHA-256 одинаковы. Строковые calutil API в reference-пути остаются текущими; их значения и отказы отдельно сверены со старыми независимыми readers. Базовые правила DAILY/COUNT=3, UTC, без исключений; прочие настройки как выше. Хеши обеих проекций совпадают до таймера. Те же 1s/count=3:

- sqlite, 1000 повторяющихся событий: 79.336 → 62.740 мс/оп; 180.517 → 85.443 МиБ выделений/оп.
- postgres, 1000 повторяющихся событий: 85.556 → 70.130 мс/оп; 180.678 → 85.608 МиБ выделений/оп.

Для PostgreSQL выделения уменьшились примерно на 53%, время — на 18%. Это сценарий владельца, без гостевых файлов и операций скачивания.

## Только кодирование повторения

Без SQL и сетевого запроса: прежний calendarRecurrenceXML против нового строкового wrapper, который тоже включает декодирование. Тело около 4 КиБ, EAS 16.1. Daily — UTC; timezone — America/New_York; exceptions-4 — четыре изменённых detached instances с текстовыми полями. Wire XML сравнивается на каждой итерации. Медианы трёх повторов по 1 с:

- daily: 14.724 → 6.172 мкс/оп; 85.266 → 23.616 КиБ выделений/оп.
- timezone: 684.971 → 601.482 мкс/оп; 166.962 → 92.707 КиБ выделений/оп.
- exceptions-4: 370.653 → 328.838 мкс/оп; 1337.488 → 1083.206 КиБ выделений/оп.

Подготовка исключений и загрузки timezone остаются существенными; ускорение одного кодировщика не переносится на весь сервис автоматически. После изменения в alloc_space-профиле остаются DecodeICS, Text/TextList, XML canonicalization/fragments и чтение объектов. Профили before/after содержат разное число операций, поэтому их общие гигабайты напрямую не сравниваются.

## Совместимость

- Замороженные pre-change ParseICS, recurrence validation, ReadRecurrence и RecurrenceExceptions проверяют точные поля, причины отказа и исключения, включая tolerant fallback, mixed UID, duplicate RID, RANGE, отсутствующий DTSTART, типы дат, RDATE, detached instances и повторное использование одного дерева.
- Замороженные component/pattern/recurrence/meeting сравниваются с новым XML для EAS 12.1, 14.1, 16.0, 16.1; all-day, четыре timezone, DST, COUNT/UNTIL, отмены и правки экземпляров. Неподдерживаемые правила по-прежнему отвергаются.
- Полная проекция календаря из 100 повторяющихся событий сверяется на SQLite/PostgreSQL. Сохраняются предыдущие тесты hash/replay/privacy, вложений, RSVP и отзыва прав.
- Текстовый getter сравнивается с прежним на шести специальных и 200 детерминированных случайных примерах: параметры с двоеточием, folding, Unicode, экранирование, пустые/повторные свойства и вложенные компоненты; восемь конкурентных readers.

## Воспроизведение

Только изолированный PostgreSQL. TAYGA_TEST_CLUSTER_POSTGRES_DSN используется postgresfixture с отдельными схемами и Cleanup; production DSN применять нельзя.

Для полного парного baseline приложены девять исходных файлов и baseline-overlay.json. Overlay также заменяет три новых compatibility/benchmark test-файла пустыми package-файлами: они ссылаются на новые API и отсутствовали в предыдущем этапе. Абсолютные пути overlay адаптировать к checkout и приложенным baseline-копиям. Из корня: `go test -c -ldflags=-w -overlay=BASELINE_OVERLAY.json ./internal/flowsync -o /tmp/before.test`; затем `go test -c -ldflags=-w ./internal/flowsync -o /tmp/after.test`.

Из internal/flowsync с GOMAXPROCS=4 и тестовым DSN последовательно выполнить оба бинарника: `-test.run=^$ -test.bench=^BenchmarkCalendarPingSnapshot$/(sqlite|postgres)/^(1|1000)$ -test.benchtime=1s -test.count=3 -test.benchmem` (значение -test.bench заключить в кавычки в shell). В новом бинарнике отдельно доступны BenchmarkCalendarRecurringSnapshot и BenchmarkCalendarRecurrenceEncoding. Без DSN PostgreSQL-случаи пропускаются. Профили построены отдельным SQLite/1000 прогоном по 5 с с -test.cpuprofile/-test.memprofile и не входят в парные цифры.

Артефакты: outputs/01a22b46-4435-7bf1-be3e-066dd96511e2/cluster-8000/calendar-recurrence-optimization в исходном каталоге tms: журналы, results.json, исходные baseline-копии, профили и контрольные суммы. Все измерения локальные: TLS, реальные ВМ/NFS, антивирус, Mattermost, отказоустойчивость и ёмкость на 8000 пользователей требуют отдельной приёмки.

## Итоговая проверка

Полные тесты с изолированным PostgreSQL DSN прошли: calutil — 0,711 с; storage — 17,777 с; flowsync — 38,196 с; httpapi — 44,391 с. Команда: `GOMAXPROCS=4 go test -p 1 -ldflags=-w ./internal/calutil ./internal/storage ./internal/flowsync ./internal/httpapi` с TAYGA_TEST_CLUSTER_POSTGRES_DSN.

`go test -race -ldflags=-w ./internal/flowsync -run '^TestCalendarTextPropertyReaderMatchesPrevious$' -count=1` прошёл, 1,670 с выполнения теста; race detector ошибок не обнаружил. Пакет cmd/tayga успешно собран через `go test -ldflags=-w ./cmd/tayga -run '^$'` (0,914 с; runtime-тесты этой командой не запускались).

Baseline повторно собран из приложенного overlay и прошёл однооперационный SQLite smoke benchmark. Этот холодный smoke не входит в итоговые парные цифры. `git diff --check` и TypeScript-проверка Canvas прошли. Изолированный PostgreSQL после проверок остановлен. Production не изменялся; публикация и установка не выполнялись.
