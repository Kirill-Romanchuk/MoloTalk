# Внутренний mTLS-контур

Внутренние Connect RPC обслуживаются на отдельном HTTPS-слушателе и не
публикуются через Caddy или хостовые порты. Клиент и сервер предъявляют
сертификаты внутреннего CA; сервисная идентичность берётся из единственного
URI SAN `urn:molotalk:service:<name>`, а точная политика процедуры решает,
какому сервису разрешён вызов.

## Конфигурация

| Переменная | Назначение |
| --- | --- |
| `INTERNAL_RPC_ENABLED` | `true` включает внутренний контур; по умолчанию выключен. |
| `INTERNAL_RPC_ADDR` | Адрес внутреннего listener, например `0.0.0.0:9443`. Не публикуется в Compose. |
| `INTERNAL_RPC_SERVER_CERT_FILE` | Серверный сертификат с DNS SAN имени сервиса и URI SAN `urn:molotalk:service:<name>`. |
| `INTERNAL_RPC_SERVER_KEY_FILE` | Закрытый ключ серверного сертификата. |
| `INTERNAL_RPC_CLIENT_CA_FILE` | PEM-файл CA (или trust bundle), которым сервер проверяет клиентские сертификаты. |
| `INTERNAL_RPC_CLIENT_CERT_FILE` | Клиентский сертификат сервиса-вызывающего. |
| `INTERNAL_RPC_CLIENT_KEY_FILE` | Закрытый ключ клиентского сертификата. |
| `INTERNAL_RPC_SERVER_CA_FILE` | PEM-файл CA (или trust bundle), которым клиент проверяет сервер. |
| `INTERNAL_RPC_SERVER_NAME` | Ожидаемое DNS-имя сервера; по умолчанию берётся из URL. |
| `INTERNAL_RPC_EXPECTED_SERVICE` | Ожидаемая сервисная идентичность сервера: `auth`, `chat`, `media`, `presence` или `gateway`. |
| `INTERNAL_RPC_TIMEOUT` | Бюджет клиентского вызова, от `100ms` до `30s`; по умолчанию `5s`. |

Серверу нужны `INTERNAL_RPC_ADDR`, пара серверного сертификата/ключа и
`INTERNAL_RPC_CLIENT_CA_FILE`. Bootstrap собирает внутренний HTTPS-сервер через
`internalrpc.Server.NewHTTPServer` до `net.Listen`. Пустой реестр, правило,
отсутствующее для зарегистрированного метода, и неполная конфигурация mTLS
приводят к отказу запуска. Клиенту нужны его пара, серверный CA,
`INTERNAL_RPC_EXPECTED_SERVICE`; цель обязана быть `https://`.

Ключи и сертификаты подключаются как файлы только на чтение, например через
Compose secret или монтирование `/run/secrets/...`; они не передаются в
аргументах командной строки и не журналируются. В тестовом Compose каталог
`deploy/tests/internal-rpc/certs/` монтируется в оба контейнера.

## Политика процедур

`internalrpc.ProposedPolicy` содержит согласованные связи:

| Процедура | Вызывающие |
| --- | --- |
| `AuthInternalService.IntrospectSession` | `gateway` |
| `ChatInternalService.GetUserChatIds` | `gateway`, `presence` |
| `ChatInternalService.CheckChatAccess` | `gateway`, `media` |
| `MediaInternalService.ReserveAttachments` | `chat` |
| `MediaInternalService.ResolveAttachmentReservation` | `chat` |
| `PresenceInternalService.Heartbeat` | `gateway` |
| `PresenceInternalService.Disconnect` | `gateway` |

Карта обязательна и должна покрывать все зарегистрированные процедуры.
Неизвестная процедура или служба в конфигурации приводит к ошибке запуска. Для конкретного вызова
отсутствие правила даёт `permission_denied` до прикладного handler. Заголовки
`Authorization`, `X-Service` и поля тела на решение не влияют.

## Включение интроспекции в Auth

В стандартном Compose Auth обслуживает публичные RPC, в том числе `Login`.
Для внутренней интроспекции добавьте в конфигурацию процесса Auth
`INTERNAL_RPC_ENABLED=true`, адрес внутреннего слушателя и три серверных
пути из таблицы. При запуске через Compose передайте переменные сервису
`auth` через локальный override и смонтируйте TLS-файлы только для чтения.
Сертификат сервера должен подтверждать DNS-имя, по которому обращается клиент,
и сервисную идентичность `auth`. Оставьте порт доступным внутри сети сервисов.

Для `IntrospectSession` Auth регистрирует только право Gateway из таблицы.
Клиент использует сертификат с идентичностью `gateway`, доверяет CA сервера и
указывает `INTERNAL_RPC_EXPECTED_SERVICE=auth`. При ошибке активной конфигурации
Auth завершает запуск до открытия публичного и внутреннего портов.

## Проверочный контур

```bash
bash deploy/tests/internal-rpc/generate-certs.sh
docker compose -p molotalk-internal-rpc \
  -f deploy/tests/internal-rpc/docker-compose.yml \
  up --build --abort-on-container-exit --exit-code-from client
docker compose -p molotalk-internal-rpc \
  -f deploy/tests/internal-rpc/docker-compose.yml down -v --remove-orphans
```

Сценарии `denied` и `timeout` запускаются через override-файлы:

```bash
docker compose -p molotalk-internal-rpc \
  -f deploy/tests/internal-rpc/docker-compose.yml \
  -f deploy/tests/internal-rpc/denied.override.yml \
  up -d server
docker compose -p molotalk-internal-rpc \
  -f deploy/tests/internal-rpc/docker-compose.yml \
  -f deploy/tests/internal-rpc/denied.override.yml \
  run --rm client
```

Аналогично используется `timeout.override.yml`. Проверочный образ собирает
тестовый бинарник `TestProbe` для платформенных проверок mTLS. Отдельный
Go integration-тест из `backend` запускает Auth с PostgreSQL и настоящим
обработчиком через `go test -tags=integration ./cmd/auth -run TestAuthWiresProtectedIntrospection`.

Для перехода на новый CA используется `transition.override.yml`: сервер
доверяет объединённому bundle старых и новых CA, поэтому старый клиент ещё
принимается. После замены сертификатов `rotation.override.yml` оставляет в
доверии только новый CA. Сначала запрос с новым сертификатом должен пройти.
Затем `legacy-client` предъявляет старый сертификат тому же серверу и
проверяет TLS-отказ по недоверенному CA.

## Смена сертификатов и CA

1. Выпустить новый CA и новые серверные/клиентские сертификаты для каждого
   экземпляра. Закрытые ключи экземпляров не должны совпадать.
2. Собрать trust bundle из старого и нового CA и раздать его обеим сторонам.
   Перезапустить участников: соединения со старыми и новыми сертификатами
   проходят проверку.
3. Перевести серверные и клиентские сертификаты на новый CA и перезапустить
   участников. Убедиться, что новые вызовы проходят, а старые соединения
   закрываются при перезапуске.
4. Удалить старый CA из обоих trust bundle, перезапустить участников. С этого
   момента старая цепочка отклоняется на TLS handshake; новые соединения
   проходят проверку и политику процедуры.
5. Для отзыва отдельного сертификата без смены CA нужен продуктивный механизм
   CRL/OCSP или короткоживущие сертификаты; #31 его не поставляет.

Смена trust bundle перезапуском завершает существующие соединения. Для
аварийного отката вернуть прежний bundle и сертификаты и перезапустить
участников; отключение `INTERNAL_RPC_ENABLED` возвращает процесс к публичному
режиму без внутреннего listener.
