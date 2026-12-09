# Надстройки Outlook через EWS

FlowSync хранит установки надстроек отдельно для каждого аутентифицированного
ящика. Делегирование почты не даёт прав просматривать или менять надстройки
владельца. Общего каталога автоматически установленных надстроек нет.

Поддержаны `InstallApp`, `GetAppManifests`, `DisableApp`, `UninstallApp` и
`GetAppMarketplaceUrl`. Ответы этих операций используют непосредственный
`ResponseClass` и `ResponseCode`, без стандартной обёртки `ResponseMessages`.
`GetAppManifests` без параметров возвращает `Manifests/Manifest`; запрос с
`ApiVersionSupported` или `SchemaVersionSupported` возвращает `Apps/App/Manifest`.
Подсказки версий принимают двух-, трёх- и четырёхчастную запись.
Манифест передаётся в base64 без изменений: Outlook выбирает применимые
требования и VersionOverrides. URL ресурсов сервер не загружает.

Установка принимает XML MailApp 1.0/1.1, GUID, четырёхчастную версию, Mailbox host,
известные разрешения и HTTPS-ресурсы. Ограничения: 256 KiB на манифест,
64 установки на ящик. DTD, структурированные/повторяющиеся аргументы,
переадресация на чужой ящик и ExchangeImpersonation отклоняются.
Установки сохраняются в таблице `outlook_apps` (миграция 129).
Отключённые установки не возвращаются клиенту; для повторной установки
надстройку нужно удалить и установить заново.

Профиль совместимости заголовка EWS ServerVersionInfo — Exchange2016
(15.1.2507.6), минимальная версия сервера для текущих клиентов надстроек.
Autodiscover EXCH/EXPR возвращает согласованный ServerVersion 73C189CB.
JSON Autodiscover по Protocol=Ews и Protocol=AutodiscoverV1 возвращает
соответствующую точку входа вместо адреса ActiveSync.
Это профиль совместимости поддержанного подмножества EWS, а не заявление
о поддержке всех возможностей Microsoft Exchange.
`GetClientAccessToken` возвращает ErrorNotSupported: сервер не выдаёт Exchange
callback-токены. Надстройкам, использующим их, требуется отдельная доработка.
aiagent использует собственный токен и ReadItem.

GET/HEAD на EWS после аутентификации возвращает страницу доступности сервиса.
Новый Outlook для Mac проверяет её при подключении; 405 приводит к сообщению
об ошибке входа даже после успешной аутентификации. SOAP остаётся на POST.

Успех серверных тестов не подтверждает доступность интерфейса надстроек в
конкретной версии/лицензии Outlook. При приёмке отдельно проверяются реальное
обнаружение манифеста клиентом, команда в ленте, панель Office.js и анализ
синтетического письма. Обычные письма нельзя отправлять модели без разрешения.

Документация Microsoft:
- https://learn.microsoft.com/en-us/exchange/client-developer/web-service-reference/getappmanifests-operation
- https://learn.microsoft.com/en-us/exchange/client-developer/web-service-reference/installapp-operation
- https://learn.microsoft.com/en-us/exchange/client-developer/web-service-reference/disableapp-operation
- https://learn.microsoft.com/en-us/exchange/client-developer/web-service-reference/uninstallapp-operation

Диагностика обнаружения в журнале FlowSync включает имена аргументов,
числовые подсказки версий, причину отклонения запроса и отсутствующие
стандартные папки. Токены, манифесты и содержимое писем в неё не записываются.
Стандартная папка `archive` соответствует реальному почтовому ящику Archive.
