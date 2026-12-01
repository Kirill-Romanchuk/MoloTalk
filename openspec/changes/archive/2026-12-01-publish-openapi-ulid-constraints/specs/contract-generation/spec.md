## MODIFIED Requirements

### Requirement: Единственный источник контрактов

Proto SHALL быть единственным источником типов, сервисов и правил buf.validate,
включая общие правила. Go, публичный TypeScript и OpenAPI 3.1 SHALL генерироваться.
HTTP security SHALL поступать из base-файла. Публичный OpenAPI SHALL публиковать
`pattern` из ULID CEL-правила `rules.proto`. Прочие непереносимые правила SHALL
явно документироваться. Генерация SHALL NOT транслировать произвольный CEL или
проверять эквивалентность схем. Сверка образцов такой проверкой не считается.

#### Scenario: Одно изменение исходного контракта

- **GIVEN** proto с max_len 4096, ULID-ограничением и диапазоном limit
- **WHEN** выполняется `buf generate`
- **THEN** generated-типы и OpenAPI получены закреплёнными плагинами, OpenAPI
  содержит maxLength 4096, границы limit и `pattern` для ULID-полей,
  ограничение идентификатора исполняется protovalidate, а регулярное
  выражение не набирается повторно вручную ни в схеме, ни в скрипте

#### Scenario: Непереносимое правило

- **GIVEN** proto с произвольным CEL, отличным от правила ULID, и штатный
  генератор OpenAPI
- **WHEN** генерируется документация и выполняется protovalidate
- **THEN** CEL исполняет protovalidate, документация явно сообщает ограничение
  отображения CEL, а проверка не заявляет, что один JSON Schema полностью
  заменяет runtime-валидацию

### Requirement: Генерация OpenAPI с base-файлом

OpenAPI SHALL генерироваться через `buf` закреплённым локальным плагином с
поддержкой `base`. Допускается обёртка публичного плагина. Она SHALL передавать
исходный запрос закреплённому плагину без правок и менять в ответе только
содержимое `.json`. Версия плагина, `opt` и base-файл SHALL оставаться в
`buf.gen.*.yaml`. Команды `buf generate` SHALL сохраняться. HTTP security SHALL
применяться из `api/openapi/base.*.yaml`.

#### Scenario: Security из base-файла

- **GIVEN** `base.public.yaml` с глобальным `bearerAuth` и исключениями для
  Register/Login/RefreshToken
- **WHEN** выполняется `buf generate` с локальным плагином
- **THEN** в `public.json` присутствуют глобальная security-схема и исключения,
  а генерация удалённым плагином не используется

#### Scenario: Обёртка не меняет остальной ответ плагина

- **GIVEN** ответ закреплённого плагина с файлами и служебными полями
- **WHEN** ответ проходит через обёртку
- **THEN** имена файлов, не `.json`-файлы и служебные поля совпадают побайтно,
  а в `.json` добавлены только строки `pattern`

## ADDED Requirements

### Requirement: Публикация ULID-ограничения в OpenAPI

Публичный OpenAPI SHALL публиковать `pattern` из CEL-правила `molotalk.v1.ulid`
в `rules.proto` для всех полей с этим правилом, включая nullable `optional`
и `items` повторяющихся полей. Генерация SHALL завершаться ошибкой при
отсутствии правила или размеченных узлов, ином CEL-выражении, неизвестной
разметке плагина или уже заданном `pattern`. Одинаковые входы SHALL давать
побайтно одинаковый OpenAPI.

#### Scenario: Три формы ULID-поля

- **GIVEN** `GetChatRequest.chat_id`, `LeaveGroupResponse.new_owner_id` и
  `SendMessageRequest.attachment_ids`
- **WHEN** проверяется `public.json`
- **THEN** у первого `type: string` и `pattern`, у второго
  `type: [string, null]` и `pattern`, у третьего `type: array` и `pattern` в
  `items`

#### Scenario: Правило изменилось

- **GIVEN** CEL-выражение `rules.proto` перестало иметь форму
  `!rule || this.matches('<regex>')`
- **WHEN** выполняется `buf generate`
- **THEN** генерация завершается ненулевым кодом с сообщением о правиле, а
  golden не переписывается

#### Scenario: Генерация повторяется

- **GIVEN** одинаковые proto, base, `buf.lock` и шаблоны
- **WHEN** `buf generate` выполняется дважды
- **THEN** `public.json` совпадает с golden, `git diff --exit-code` пуст
