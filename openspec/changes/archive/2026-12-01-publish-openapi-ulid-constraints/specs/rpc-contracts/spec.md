## ADDED Requirements

### Requirement: Описание допустимых данных во внешнем OpenAPI

Публичный OpenAPI SHALL отражать правила runtime: формат ULID, `maxLength`
текста 4096 символов, `maxItems`/`minItems`, границы и `format: int32` чисел,
nullable для `optional` и пустой массив для `repeated`. Обязательность скаляров
и nullable SHALL сверяться с protovalidate и сериализацией ответов. Расхождения
SHALL фиксироваться в `comparison.md` и тестах. Bearer, коды ошибок, typed
details и отсутствие внутренних методов SHALL сохраняться.

#### Scenario: Образцы сходятся с runtime

- **GIVEN** таблица образцов: корректные ULID с первым символом 0 и 7, пустой
  ULID, символ I, L, O и U, строчные буквы, 25 и 27 символов, первый символ 8,
  перевод строки в конце; текст 4096 и 4097 символов; `sizeBytes` 0,
  20971520, 20971521 и −1; `limit` 1, 100, 0 и 101; пять и шесть
  `attachmentIds`; пустой `attachmentIds` и отсутствующий `optional`
- **WHEN** образцы проходят protovalidate в Go и вычислитель опубликованной
  схемы в TypeScript-тесте
- **THEN** вердикты совпадают с таблицей, а все расхождения схемы и runtime
  перечислены в ней явно

#### Scenario: Обязательность и nullable

- **GIVEN** proto и golden
- **WHEN** выполняется тест семантики
- **THEN** `type` содержит `null` ровно у `optional`-полей, `required` схемы
  содержит ровно поля с `field_behavior = REQUIRED` и
  `buf.validate.field.required`, а `pattern`, `maxLength`, `minLength`,
  `minimum`, `maximum`, `maxItems`, `minItems` совпадают с правилами proto

#### Scenario: Прежняя семантика API

- **GIVEN** публичный OpenAPI до и после изменения
- **WHEN** сравниваются пути, security, ответы и typed details
- **THEN** 29 публичных путей, `bearerAuth`, `security: []` для Register, Login
  и RefreshToken, ответы `default` и отсутствие внутренних методов не
  изменились
