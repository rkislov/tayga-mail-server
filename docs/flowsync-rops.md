# Outlook для Windows и MAPI/HTTP

Контрольная точка для классического Outlook в режиме кэширования. Диспетчер распознаёт 126 из 126 клиентских операций по таблице MS-OXCROPS §2.2.2. Ещё четыре кода относятся к ответам сервера. Это инвентаризация маршрутов, а не процент совместимости. Даже при успешном Execute нужно проверять результат каждой операции, длины полей, последовательность изменений и состояние после повторного входа.

## Источники и воспроизводимость

- [Обзор Exchange Server Protocols MS-OXPROTO](https://learn.microsoft.com/en-us/openspecs/exchange_server_protocols/ms-oxproto/5568006a-3827-4faf-a29b-41394780860a)
- [Идентификаторы операций MS-OXCROPS](https://learn.microsoft.com/en-us/openspecs/exchange_server_protocols/ms-oxcrops/6c623489-576d-45ef-9288-5b62b73c6961)
- [Синхронизация и FastTransfer MS-OXCFXICS](https://learn.microsoft.com/en-us/openspecs/exchange_server_protocols/ms-oxcfxics/b9752f3d-d50d-44b8-9e6b-608a117c8532)
- [Комплект Exchange Server Protocols, ZIP](https://officeprotocoldocs-f5hpbjgea6b8gneq.b02.azurefd.net/files/Zip_Files/Exchange_Protocols.zip). Снимок из 129 PDF, SHA-256 `e3729e5712fd11b087a2c3560d5490d54afed04f2ca80562cbeb6020373c9f88`. Редакция MS-OXCROPS от 20.05.2025. Для обновления используйте актуальную ссылку Microsoft и сверяйте версию.

## Реестр операций MS-OXCROPS

«Есть» означает, что диспетчер разбирает запрос. Поддержка конкретных объектов, флагов и побочных эффектов может быть частичной. «Нет» означает, что Execute прерывается на неизвестной операции. «Ответ» исключён из числа запросов. Из четырёх ответов Тайга формирует RopNotify. Строки с резервными кодами пропущены. В частности, §2.2.2 резервирует 0xA3, хотя §2.2.9.4 описывает RopWriteStreamExtended. Для подсчёта используется только §2.2.2.

| Код | Операция | Раздел | Разбор запроса |
| --- | --- | --- | --- |
| 0x01 | RopRelease | 2.2.15.3 | Есть |
| 0x02 | RopOpenFolder | 2.2.4.1 | Есть |
| 0x03 | RopOpenMessage | 2.2.6.1 | Есть |
| 0x04 | RopGetHierarchyTable | 2.2.4.13 | Есть |
| 0x05 | RopGetContentsTable | 2.2.4.14 | Есть |
| 0x06 | RopCreateMessage | 2.2.6.2 | Есть |
| 0x07 | RopGetPropertiesSpecific | 2.2.8.3 | Есть |
| 0x08 | RopGetPropertiesAll | 2.2.8.4 | Есть |
| 0x09 | RopGetPropertiesList | 2.2.8.5 | Есть |
| 0x0A | RopSetProperties | 2.2.8.6 | Есть |
| 0x0B | RopDeleteProperties | 2.2.8.8 | Есть |
| 0x0C | RopSaveChangesMessage | 2.2.6.3 | Есть |
| 0x0D | RopRemoveAllRecipients | 2.2.6.4 | Есть |
| 0x0E | RopModifyRecipients | 2.2.6.5 | Есть |
| 0x0F | RopReadRecipients | 2.2.6.6 | Есть |
| 0x10 | RopReloadCachedInformation | 2.2.6.7 | Есть |
| 0x11 | RopSetMessageReadFlag | 2.2.6.11 | Есть |
| 0x12 | RopSetColumns | 2.2.5.1 | Есть |
| 0x13 | RopSortTable | 2.2.5.2 | Есть |
| 0x14 | RopRestrict | 2.2.5.3 | Есть |
| 0x15 | RopQueryRows | 2.2.5.4 | Есть |
| 0x16 | RopGetStatus | 2.2.5.6 | Есть |
| 0x17 | RopQueryPosition | 2.2.5.7 | Есть |
| 0x18 | RopSeekRow | 2.2.5.8 | Есть |
| 0x19 | RopSeekRowBookmark | 2.2.5.9 | Есть |
| 0x1A | RopSeekRowFractional | 2.2.5.10 | Есть |
| 0x1B | RopCreateBookmark | 2.2.5.11 | Есть |
| 0x1C | RopCreateFolder | 2.2.4.2 | Есть |
| 0x1D | RopDeleteFolder | 2.2.4.3 | Есть |
| 0x1E | RopDeleteMessages | 2.2.4.11 | Есть |
| 0x1F | RopGetMessageStatus | 2.2.6.9 | Есть |
| 0x20 | RopSetMessageStatus | 2.2.6.8 | Есть |
| 0x21 | RopGetAttachmentTable | 2.2.6.17 | Есть |
| 0x22 | RopOpenAttachment | 2.2.6.12 | Есть |
| 0x23 | RopCreateAttachment | 2.2.6.13 | Есть |
| 0x24 | RopDeleteAttachment | 2.2.6.14 | Есть |
| 0x25 | RopSaveChangesAttachment | 2.2.6.15 | Есть |
| 0x26 | RopSetReceiveFolder | 2.2.3.3 | Есть |
| 0x27 | RopGetReceiveFolder | 2.2.3.2 | Есть |
| 0x29 | RopRegisterNotification | 2.2.14.1 | Есть |
| 0x2A | RopNotify | 2.2.14.2 | Ответ |
| 0x2B | RopOpenStream | 2.2.9.1 | Есть |
| 0x2C | RopReadStream | 2.2.9.2 | Есть |
| 0x2D | RopWriteStream | 2.2.9.3 | Есть |
| 0x2E | RopSeekStream | 2.2.9.8 | Есть |
| 0x2F | RopSetStreamSize | 2.2.9.7 | Есть |
| 0x30 | RopSetSearchCriteria | 2.2.4.4 | Есть |
| 0x31 | RopGetSearchCriteria | 2.2.4.5 | Есть |
| 0x32 | RopSubmitMessage | 2.2.7.1 | Есть |
| 0x33 | RopMoveCopyMessages | 2.2.4.6 | Есть |
| 0x34 | RopAbortSubmit | 2.2.7.2 | Есть |
| 0x35 | RopMoveFolder | 2.2.4.7 | Есть |
| 0x36 | RopCopyFolder | 2.2.4.8 | Есть |
| 0x37 | RopQueryColumnsAll | 2.2.5.12 | Есть |
| 0x38 | RopAbort | 2.2.5.5 | Есть |
| 0x39 | RopCopyTo | 2.2.8.12 | Есть |
| 0x3A | RopCopyToStream | 2.2.9.9 | Есть |
| 0x3B | RopCloneStream | 2.2.9.13 | Есть |
| 0x3E | RopGetPermissionsTable | 2.2.10.2 | Есть |
| 0x3F | RopGetRulesTable | 2.2.11.2 | Есть |
| 0x40 | RopModifyPermissions | 2.2.10.1 | Есть |
| 0x41 | RopModifyRules | 2.2.11.1 | Есть |
| 0x42 | RopGetOwningServers | 2.2.3.6 | Есть |
| 0x43 | RopLongTermIdFromId | 2.2.3.8 | Есть |
| 0x44 | RopIdFromLongTermId | 2.2.3.9 | Есть |
| 0x45 | RopPublicFolderIsGhosted | 2.2.3.7 | Есть |
| 0x46 | RopOpenEmbeddedMessage | 2.2.6.16 | Есть |
| 0x47 | RopSetSpooler | 2.2.7.4 | Есть |
| 0x48 | RopSpoolerLockMessage | 2.2.7.5 | Есть |
| 0x49 | RopGetAddressTypes | 2.2.7.3 | Есть |
| 0x4A | RopTransportSend | 2.2.7.6 | Есть |
| 0x4B | RopFastTransferSourceCopyMessages | 2.2.12.6 | Есть |
| 0x4C | RopFastTransferSourceCopyFolder | 2.2.12.5 | Есть |
| 0x4D | RopFastTransferSourceCopyTo | 2.2.12.7 | Есть |
| 0x4E | RopFastTransferSourceGetBuffer | 2.2.12.4 | Есть |
| 0x4F | RopFindRow | 2.2.5.13 | Есть |
| 0x50 | RopProgress | 2.2.8.13 | Есть |
| 0x51 | RopTransportNewMail | 2.2.7.7 | Есть |
| 0x52 | RopGetValidAttachments | 2.2.6.18 | Есть |
| 0x53 | RopFastTransferDestinationConfigure | 2.2.12.1 | Есть |
| 0x54 | RopFastTransferDestinationPutBuffer | 2.2.12.2 | Есть |
| 0x55 | RopGetNamesFromPropertyIds | 2.2.8.2 | Есть |
| 0x56 | RopGetPropertyIdsFromNames | 2.2.8.1 | Есть |
| 0x57 | RopUpdateDeferredActionMessages | 2.2.11.3 | Есть |
| 0x58 | RopEmptyFolder | 2.2.4.9 | Есть |
| 0x59 | RopExpandRow | 2.2.5.16 | Есть |
| 0x5A | RopCollapseRow | 2.2.5.17 | Есть |
| 0x5B | RopLockRegionStream | 2.2.9.10 | Есть |
| 0x5C | RopUnlockRegionStream | 2.2.9.11 | Есть |
| 0x5D | RopCommitStream | 2.2.9.5 | Есть |
| 0x5E | RopGetStreamSize | 2.2.9.6 | Есть |
| 0x5F | RopQueryNamedProperties | 2.2.8.10 | Есть |
| 0x60 | RopGetPerUserLongTermIds | 2.2.3.10 | Есть |
| 0x61 | RopGetPerUserGuid | 2.2.3.11 | Есть |
| 0x63 | RopReadPerUserInformation | 2.2.3.12 | Есть |
| 0x64 | RopWritePerUserInformation | 2.2.3.13 | Есть |
| 0x66 | RopSetReadFlags | 2.2.6.10 | Есть |
| 0x67 | RopCopyProperties | 2.2.8.11 | Есть |
| 0x68 | RopGetReceiveFolderTable | 2.2.3.4 | Есть |
| 0x69 | RopFastTransferSourceCopyProperties | 2.2.12.8 | Есть |
| 0x6B | RopGetCollapseState | 2.2.5.18 | Есть |
| 0x6C | RopSetCollapseState | 2.2.5.19 | Есть |
| 0x6D | RopGetTransportFolder | 2.2.7.8 | Есть |
| 0x6E | RopPending | 2.2.14.3 | Ответ |
| 0x6F | RopOptionsData | 2.2.7.9 | Есть |
| 0x70 | RopSynchronizationConfigure | 2.2.13.1 | Есть |
| 0x72 | RopSynchronizationImportMessageChange | 2.2.13.2 | Есть |
| 0x73 | RopSynchronizationImportHierarchyChange | 2.2.13.4 | Есть |
| 0x74 | RopSynchronizationImportDeletes | 2.2.13.5 | Есть |
| 0x75 | RopSynchronizationUploadStateStreamBegin | 2.2.13.9 | Есть |
| 0x76 | RopSynchronizationUploadStateStreamContinue | 2.2.13.10 | Есть |
| 0x77 | RopSynchronizationUploadStateStreamEnd | 2.2.13.11 | Есть |
| 0x78 | RopSynchronizationImportMessageMove | 2.2.13.6 | Есть |
| 0x79 | RopSetPropertiesNoReplicate | 2.2.8.7 | Есть |
| 0x7A | RopDeletePropertiesNoReplicate | 2.2.8.9 | Есть |
| 0x7B | RopGetStoreState | 2.2.3.5 | Есть |
| 0x7E | RopSynchronizationOpenCollector | 2.2.13.7 | Есть |
| 0x7F | RopGetLocalReplicaIds | 2.2.13.13 | Есть |
| 0x80 | RopSynchronizationImportReadStateChanges | 2.2.13.3 | Есть |
| 0x81 | RopResetTable | 2.2.5.15 | Есть |
| 0x82 | RopSynchronizationGetTransferState | 2.2.13.8 | Есть |
| 0x86 | RopTellVersion | 2.2.12.9 | Есть |
| 0x89 | RopFreeBookmark | 2.2.5.14 | Есть |
| 0x90 | RopWriteAndCommitStream | 2.2.9.12 | Есть |
| 0x91 | RopHardDeleteMessages | 2.2.4.12 | Есть |
| 0x92 | RopHardDeleteMessagesAndSubfolders | 2.2.4.10 | Есть |
| 0x93 | RopSetLocalReplicaMidsetDeleted | 2.2.13.12 | Есть |
| 0xF9 | RopBackoff | 2.2.15.2 | Ответ |
| 0xFE | RopLogon | 2.2.3.1 | Есть |
| 0xFF | RopBufferTooSmall | 2.2.15.1 | Ответ |

## Как проверять совместимость

[Список редакций и контрольные суммы всех PDF](flowsync-protocols.tsv) охватывает весь комплект. У каждого прикладного сценария свой набор зависимостей. Проверка классического Outlook начинается с MS-OXPROTO. Протоколы Exchange ActiveSync (MS-AS*) и веб-служб (MS-OXWS*) проверяются отдельными клиентскими сценариями.

| Сценарий | Основные спецификации | Где проверять в internal/flowsync | Что требуется проверить дополнительно |
| --- | --- | --- | --- |
| Создать профиль, восстановить сессию | MS-OXDSCLI, MS-OXDISCO, MS-OXCMAPIHTTP, MS-OXCSTOR | TestFlowSyncMAPIHTTP, verifyMAPIProfile | Повторный вход после истечения сессии, разрыв соединения в середине Execute, восстановление после перезапуска клиента |
| Разрешить адрес и открыть адресную книгу | MS-OXNSPI, MS-OXOABK, MS-OXOAB | verifyNSPIHTTP | Полная и инкрементальная загрузка автономной адресной книги, неоднозначные адресаты |
| Открыть папку и изменить представление | MS-OXCFOLD, MS-OXCTABL, MS-OXCDATA, MS-OXCPRPT, MS-OXOCFG | verifyMAPIFolderProperties, verifyMAPITableSorting, verifyOutlookStreams, verifyViewProperties | Восстановление произвольного представления после повторного входа. Для общих папок отдельно проверить отзыв доступа |
| Выполнить F9 в режиме кэширования | MS-OXCFXICS, MS-OXCMAPIHTTP, MS-OXCNOTIF | verifyMAPISynchronization, verifyMAPIOfflineReplica, TestMAPIConformanceFAI | Повторный F9 без новых изменений, конфликт двух клиентов, прерванная передача, повтор после перезапуска с тем же OST |
| Переместить письмо, изменить прочитанность, удалить и восстановить | MS-OXCFOLD, MS-OXCMSG, MS-OXCFXICS | verifyMAPIOfflineReplica и тесты хранилища | Прямые ROP перемещения, удаления и отметок прочтения. Проверить обе стороны перемещения, права, конфликты и отсутствие повторной доставки |
| Сохранить черновик, отправить письмо или приглашение | MS-OXCMSG, MS-OXOMSG, MS-OXCMAIL, MS-OXCICAL, MS-OXOCAL | verifyMAPIWriting, verifyTransportSend, verifyMAPIDelegateSend, verifyMAPIPIM | Вложенные письма, недоставка, календарные исключения и отмены, повторная отправка после потери подтверждения |
| Изменить правила и права доступа | MS-OXORULE, MS-OXCPERM, MS-OXODLGT | verifyMAPIRules, verifyMAPIDelegateSend, TestMAPIModifyPermissions, TestMAPISearchAndRevoke, TestMAPICollectionACL | Изменение прав из Outlook, отзыв доступа в активном профиле и отложенные действия правил |

В столбце с тестами перечислены точки входа. Для приёмки конкретного сценария нужны отдельные проверки содержимого ответа, сохранённого состояния и работоспособности клиента. Успешный код статуса не подтверждает корректность сериализации.

### Границы текущей реализации

- MS-OXCPRPT §§3.2.5.1–6, 3.2.5.9–10. Перечисление свойств реализовано для ящика, папок и служебных сообщений. Удаление полей реализовано для редактируемого служебного сообщения и вступает в силу после SaveChangesMessage. Проверяются неизменяемые поля, отмена без сохранения, типы без явного указания, поиск имён по GUID и регистронезависимые названия интернет-заголовков. Строковые свойства служебных сообщений в режиме String8 пока используют Windows-1252.
- MS-OXCPRPT §§3.2.5.16, 3.2.5.18, 3.2.5.23. Проверяются размер потока, смещение от начала, текущей позиции и конца, ошибки границ, заполнение промежутка нулями и совмещённая запись с фиксацией. Тесты проверяют копирование, клонирование потоков, блокировки диапазонов и освобождение по тайм-ауту. Блокировки действуют в пределах одного процесса.
- MS-OXCTABL §§3.2.5.6–7, 3.2.5.11, 3.2.5.13. Табличные операции синхронные. Проверяются статус, отказ отмены при отсутствии фоновой операции, дробная позиция курсора и независимость доступных столбцов от SetColumns. Для служебных таблиц учитываются сохранённые свойства текущей папки. Набор типов и столбцов ограничен реализацией поставщиков строк.
- MS-OXCFXICS §§2.2.4.3.14, 2.2.4.3.20, 3.2.5.8, 3.2.5.9, 3.2.5.10, 3.2.5.12. Тесты сверяют двоичный формат заголовка изменения, фильтры скрытых объектов (FAI), порядок выдачи и явное замещение пустых коллекций. Поддерживаются выгрузка папок и сообщений, включая FAI, и фрагментированная загрузка свойств в редактируемое служебное сообщение, черновик или вложение с отдельным сохранением. Размер передачи ограничен. В режиме UseCpid одиночные строки передаются в UTF-16LE и Windows-1252. Полный импорт дерева папок, другие кодовые страницы и произвольные ограничения выборки в SynchronizationConfigure требуют отдельной реализации.
- MS-OXCPERM и MS-OXODLGT. Владелец меняет права на общие папки и коллекции. Проверяются отдельные полномочия делегата на чтение, добавление, изменение и удаление. Выдача доступа к папке сама по себе не даёт права отправлять сообщения от имени владельца. В тестах TestMAPISharedCopyAfterMove и TestMAPIMailRevokeAtWrite права проверяются повторно при выдаче фрагмента и при записи в базу. Сведения о сервере относятся к локальным папкам Тайги. Репликация общедоступных папок Exchange не реализована.
- MS-OXCFOLD и MS-OXCMSG. Проверяются операции с папками, статус сообщений, поиск, перенос, копирование и удаление с учётом прав. Вложенное письмо формата `message/rfc822` можно открыть только для чтения.
- MS-OXCSTOR, MS-OXOMSG и MS-OXORULE. Учитываются настройки папок доставки, регистрация диспетчера и уведомления о доставленных сообщениях. Сервер выполняет операции синхронно, поэтому RopProgress не имеет фонового задания. После передачи сообщения в SMTP оно выходит из очереди MAPI. Отдельная очередь клиентских действий DAM не создаётся.
- Для проверки F9 тесты сохраняют и заново открывают служебный объект. В ответах CopyTo → GetBuffer и GetPropertiesSpecific сравниваются ключ изменения, список предшествующих версий, время изменения и класс. Данные генерирует тест. Для проверки реального профиля нужны отдельные наблюдения клиента.

### Повторная проверка

Обычный прогон без доступа к Microsoft проверяет все 256 значений байта операции, включая зарезервированные коды. Интеграционные тесты используют локальный HTTPS-сервер и временные базы.

```
CGO_ENABLED=0 go test -count=1 -run '^Test(MAPI.*|FlowSyncMAPIHTTP)$' ./internal/flowsync
go test -race -count=1 -run '^Test(MAPI.*|FlowSyncMAPIHTTP)$' ./internal/flowsync
```

Для PostgreSQL укажите адрес временной базы в переменной `TAYGA_TEST_CLUSTER_POSTGRES_DSN`. Тест создаёт изолированную схему. При отсутствии переменной тест пропускается, поэтому проверьте наличие строки `PASS: TestFlowSyncMAPIHTTPPostgres` в выводе.

```
go test -count=1 -v -run '^Test(FlowSyncMAPIHTTPPostgres|MAPI(ModifyPermissions|SearchAndRevoke|CollectionACL|SharedCopyAfterMove|MailOperations|MailRevokeAtWrite))$' ./internal/flowsync
```

Для независимой сверки скачайте ZIP по ссылке Microsoft выше. Скрипту нужны Python 3, pdftotext и Go. Он читает архив локально, сравнивает версии и SHA-256 всех PDF, затем сверяет реестр с таблицей из оригинала MS-OXCROPS. При расхождениях он возвращает ненулевой код. В обычном CI архив не нужен.

```
python3 scripts/check-outlook-protocols.py /path/to/Exchange_Protocols.zip
```

При смене редакции сначала изучите список изменений в соответствующих документах. Ключ `--print-inventory` выводит новый список в stdout для сравнения. Обновляйте реестр и проверку поведения вместе с реализацией. Включайте в тест запрос с последующей операцией в том же Execute, повторное открытие, ошибку прав и повтор после отказа. Для изменений хранилища проверяйте SQLite и PostgreSQL. Публиковать архив и данные рабочих ящиков в репозитории не требуется.
