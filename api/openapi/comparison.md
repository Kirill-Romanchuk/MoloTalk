# Сверка с исходным OpenAPI HLD

Источник: `openapi.json` из материалов HLD (SHA-256
`17eedbb8627022554792728a4bb36afea4b8b535932ef6ef1a3c5b93d2a1bfeb`); снимок
хранился в `api/materials/` до change `simplify-contract-tooling`.
Результат: `api/gen/openapi/public.json` и `api/gen/openapi/internal.json`.

Сверка выполнена один раз вручную; дальше действует golden и обычный diff.

## Состав методов

| Сервис | Методов в HLD | В контракте | Пути |
|---|---:|---:|---|
| AuthService | 8 | 8 | сохранены |
| ChatService | 16 | 16 | сохранены |
| MediaService | 4 | 4 | сохранены |
| PresenceService | 1 | 1 | сохранён |
| **Итого внешних** | **29** | **29** | `/molotalk.v1.<Service>/<Method>` |
| AuthInternalService | 1 | 1 | новый `/molotalk.internal.v1.AuthInternalService/IntrospectSession` |
| ChatInternalService | 2 | 2 | новые `/molotalk.internal.v1.ChatInternalService/...` |
| PresenceInternalService | 2 | 2 | новые `/molotalk.internal.v1.PresenceInternalService/...` |

Пять внутренних методов (`AuthService/IntrospectSession`, `ChatService/CheckChatAccess`,
`ChatService/GetUserChatIds`, `PresenceService/Heartbeat`, `PresenceService/Disconnect`)
перенесены из публичного пакета; внешние 29 путей не изменились.

## Рассмотренные отличия

| Отличие | Где видно | Объяснение |
|---|---|---|
| Имена схем стали полными (`molotalk.v1.SendMessageRequest`) | `$ref` в public.json | Правило плагина; DTO не пропали |
| Enum-значения с префиксом (`CHAT_KIND_GROUP`, `MEMBER_ROLE_ADMIN`) | схемы enum | D9, настоящие proto-enum |
| `sizeBytes` — JSON-number int32 (было строкой) | `PrepareUploadRequest`, `Attachment` | D9, границы 0…20971520 |
| `Timestamp`/`Empty` — WKT | даты и пустые ответы | D9 |
| Обязательные массивы помечены `REQUIRED`, допускают `[]` | `required` в схемах | D3, документированное исключение |
| `optional`-поля могут допускать `null` в схеме | `UpdateProfileRequest.clearAvatar` и др. | Ограничение генератора; runtime protovalidate строже, ответы `null` не выдают |
| Произвольный CEL не исполняется схемой | `ReceiptUpdated` oneof | Ограничение генератора; исполнитель — protovalidate. Исключение — правило ULID (см. ниже) |
| Security: `bearerAuth` и `mutualTLS` из base-файлов | `components.securitySchemes` | Регистрация/вход/refresh имеют `security: []`; внутренние операции требуют mTLS |

## Проверки

```
public paths:   29
internal paths: 5
Login.security:   []            Register/RefreshToken: []
GetMe.security:   null (наследует bearerAuth)
internal:         mutualTLS
text.maxLength:   4096
attachmentIds:    maxItems 5, items.pattern ULID (публикуется из rules.proto, R06)
```

Необъяснённых пропусков методов, полей и обязательности не найдено. Все отличия
перечислены в таблице отклонений design.md (D9).

## Обязательность скалярных полей

Generated OpenAPI попадает в `required` только для полей с явной аннотацией:
`google.api.field_behavior = REQUIRED` (обязательные массивы) и
`buf.validate.field.required` (сообщения и optional-поля). HLD размечал
`required` шире — на 33 поля в 10 DTO и на поля запросов (`LoginRequest`,
`SendMessageRequest` и другие).

Решение: обязательность скалярных полей обеспечивается правилами protovalidate
(`min_len`, `gte`, для ULID — CEL-правило), а не JSON Schema. Пустая строка или
нулевой идентификатор отклоняются на стороне сервера до вызова метода; тесты
`validation_rules_test.go` проверяют границы. Массовая расстановка
`field_behavior = REQUIRED` изменила бы generated-клиенты, поэтому выполняется
отдельным решением, а не в рамках первой сверки. Расхождение перечислено в
таблице отклонений design.md (D9).

## ULID: pattern из rules.proto (R06, F06)

В change `simplify-contract-tooling` повторяющийся регэксп ULID (75 вхождений)
был заменён предопределённым правилом `(buf.validate.field).string.(molotalk.v1.ulid)`.
Protovalidate исполняет его как CEL, а генератор OpenAPI выводил только служебный
текст в `description`, поэтому `pattern` в схемах пропал. Отклонение F06 снято
change `publish-openapi-ulid-constraints`:

- `public.json` содержит `pattern` `^[0-7][0-9A-HJKMNP-TV-Z]{25}$` у всех 62
  ULID-узлов: у обязательного поля (`type: string`), у `optional` (`type:
  [string, null]`) и у `items` повторяющегося поля;
- выражение берётся из `rules.proto` обёрткой плагина
  (`ulid-pattern-plugin.mjs`), других копий нет; `description` с маркером
  правила не менялся;
- `internal.json` не менялся (вне области карточки);
- golden отличается от вывода плагина только 62 строками `pattern`; результат
  воспроизводится двумя запусками (`openapi-ulid.test.mjs`).

Остальные `pattern` (username, identifier, filename) всегда публиковались
генератором и сохранены.

## Сверка обязательности скаляров и nullable (R06)

Проверка выполняется тестом `openapi-semantics.test.mjs` по всем полям публичных
proto и таблицей образцов `openapi-samples.json` (Go protovalidate и схема).

| Вопрос | Схема | Runtime | Итог |
|---|---|---|---|
| `optional`-поле | `type: [T, "null"]` | отсутствие и `null` = не задано; явное пустое значение проверяется правилами; ответы `null` не выдают | совпадает |
| Скаляр без `optional` | не в `required`, не nullable | значение по умолчанию проверяется правилами (`min_len`, `gte`, ULID, enum `not_in 0`); в ответах поле есть всегда (`EmitDefaultValues`) | **расхождение документировано**: пропуск поля схема допускает, runtime отвергает |
| Массив `REQUIRED` | в `required`, допускает `[]` | отсутствие = `[]`; сервер всегда выдаёт массив | совпадает для ответов, схема строже парсера |
| `repeated` без аннотации | не в `required`, `[]` допустим | `[]` и отсутствие эквивалентны; `null` читается как `[]` | схема не допускает `null` |
| Сообщение с `required = true` | в `required` | пустое сообщение отвергается | совпадает |
| Текст | `maxLength: 4096` (code points) | `max_len: 4096` (символы) | совпадает, проверено 4096/4097 вне BMP |
| `int32` | `format: int32`, `minimum/maximum` | `gte/lte` и разбор protojson | совпадает; число строкой схема не принимает (D9) |
| Неизвестные поля | `additionalProperties: false` | `DiscardUnknown` | схема строже |
| Enum | только имена значений, `not` для `UNSPECIFIED` | имя или номер | схема строже |

Что не меняется: публикация `required` для скаляров потребовала бы
`field_behavior = REQUIRED` в proto и изменила бы сгенерированных клиентов; это
остаётся решением владельца (Q3). Тест закрепляет текущее состояние, чтобы смена
была осознанной.

Отдельное наблюдение, не относящееся к R06: операции `Register`, `Login` и
`RefreshToken` берутся из `base.public.yaml` без `responses` и `operationId`
(плагин не объединяет их с сгенерированной операцией). Требует отдельного issue.
