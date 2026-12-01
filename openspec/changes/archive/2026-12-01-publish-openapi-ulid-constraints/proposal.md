# Proposal

## Why

Карточка R06 (F06, NF_Cap_1). Внешний клиент должен получать точное описание допустимых данных. Сейчас ULID-ограничение — предопределённое CEL-правило `(buf.validate.field).string.(molotalk.v1.ulid)`. Protovalidate исполняет его в рантайме, но генератор OpenAPI CEL не выводит: в `api/gen/openapi/public.json` у 62 ULID-узлов нет `pattern`, есть только служебный текст `molotalk.v1.ulid = true // must be a ULID` в `description`. Клиент по схеме не может отличить ULID от произвольной строки, а `comparison.md` фиксирует это как непроверяемое отклонение.

## What Changes

- Публиковать ULID-ограничение в публичном OpenAPI как JSON Schema `pattern` для обязательных, `optional` (nullable) и `repeated` (в `items`) ULID-полей. Регулярное выражение берётся из единственного источника — CEL-выражения в `api/proto/molotalk/v1/rules.proto`, второй копии нет.
- Подключить публикацию внутри текущей цепочки Buf: команды `buf generate` не меняются, меняется только запись плагина в `buf.gen.openapi.public.yaml` — тонкая обёртка запускает тот же закреплённый `protoc-gen-connect-openapi@v0.30.0` и добавляет `pattern` в его ответ. Обёртка падает, если разметка плагина или правило изменились.
- Пересоздать golden `api/gen/openapi/public.json`: изменение только добавление строк `pattern`, остальные байты прежние.
- Добавить тесты семантики: сверка proto-правил с golden (ULID required/optional/repeated, `maxLength` 4096, `maxItems`, границы int32, nullable), таблица образцов, общая для Go (protovalidate) и TypeScript/JSON Schema, проверка обёртки и воспроизводимости.
- Зафиксировать в `comparison.md` и `api/README.md` итог сверки обязательности скаляров и nullable с входными и выходными правилами.

## Capabilities

### New Capabilities

Нет.

### Modified Capabilities

- `contract-generation` — публикация ULID-ограничения в OpenAPI из единственного источника и условие, при котором допустима тонкая обёртка вокруг закреплённого плагина.
- `rpc-contracts` — внешний OpenAPI описывает ULID, длины, числовые границы и nullable так же, как исполняет runtime.

## Impact

R06, NF_Cap_1, HLD §4.1–4.2, §4.7, решение владельца Q3. Меняются `api/buf.gen.openapi.public.yaml`, `api/gen/openapi/public.json`, документация API и тесты. Wire-типы, proto, серверные правила, Go и TypeScript-код из `backend/gen/` и `api/src/gen/`, SQL, внутренний OpenAPI и цепочка `buf format/lint/build/breaking` не меняются. Для внешних клиентов, генерирующих код или валидацию из OpenAPI, проверка ULID становится строже: невалидный идентификатор отвергается на клиенте так же, как на сервере.

## Допущения до решения Q3

Q3 (поддерживаемые внешние клиенты и способ публикации) не закрыт. До ответа владельца принято наименее ломающее решение — вернуть `pattern` в прежней форме, которую давал OpenAPI до change `simplify-contract-tooling`; текст `description`, `required` скаляров и внутренний OpenAPI не меняются. Если при согласовании выберут иной способ, правится только обёртка и golden.
