# Tasks

## 1. Предложение и источник правила

- [x] 1.1 Оформить change OpenSpec: proposal, design, дельты `contract-generation` и `rpc-contracts`, `tasks.md`. Зафиксировать допущения до решения Q3.
- [x] 1.2 Реализовать чтение правила ULID из `rules.proto` (идентификатор, сообщение, regex) с жёсткой формой и ошибками. Проверить корректный файл, иное выражение, обратный слэш, отсутствие правила.

## 2. Публикация pattern и обёртка плагина

- [x] 2.1 Реализовать текстовую вставку `pattern` по маркеру плагина с проверками (нет маркеров, уже есть `pattern`, неизвестная разметка). Проверить отступы, остальные байты, nullable, `items`, идемпотентность.
- [x] 2.2 Реализовать обёртку `local`-плагина Buf с разбором рамки `CodeGeneratorResponse` без зависимостей. Проверить подставным внутренним плагином: служебные поля и не-JSON файлы побайтно, ошибка внутреннего плагина, ненулевой код при ошибке публикации.
- [x] 2.3 Переключить `buf.gen.openapi.public.yaml` на обёртку, не меняя версию плагина, `opt`, `base` и команды `buf generate`.
- [x] 2.4 Обновить golden `api/gen/openapi/public.json` и проверить: добавлено ровно 62 строки `pattern`, остальные байты прежние, снятие `pattern` и повторное применение дают тот же файл.

## 3. Тесты семантики

- [x] 3.1 Сверить proto и golden сканером `.proto`: ULID (обязательный, `optional`, `repeated`), `maxLength` 4096, `min/max` строк, границы и `format` int32, `minItems/maxItems`, nullable, `required`.
- [x] 3.2 Добавить таблицу образцов `openapi-samples.json` и Go-тест protovalidate. Проверить invalid ULID, 4096/4097, границы int32, `limit`, `attachmentIds` 5/6, пустой массив, отсутствие `optional`.
- [x] 3.3 Добавить Node-тест вычислителя схемы на тех же образцах, включая явные расхождения схемы и runtime. Проверить сохранение Bearer, `security: []`, 29 путей и отсутствие внутренних методов.

## 4. Документация и закрытие

- [x] 4.1 Обновить `api/README.md`, `comparison.md`, `docs/ci.md`: обёртка, форма публикации, итог сверки скаляров и nullable, снятие отклонения F06.
- [x] 4.2 Прогнать доступные локально проверки (Node-тесты, `git diff --check`, JSON-валидность golden) и зафиксировать результат. Go, `buf generate` и OpenSpec CLI в среде отсутствуют: подтверждает CI.
- [x] 4.3 Подготовить описание PR по шаблону с `Closes #<номер карточки>`.

## Workflow follow-up

- [PR #67](https://github.com/MoloTeam/MoloTalk/pull/67) влит с зелёным CI. В [PR #68](https://github.com/MoloTeam/MoloTalk/pull/68) требования перенесены в действующие `contract-generation` и `rpc-contracts`. Строгая валидация изменения и действующих спецификаций прошла.
- Закрыть вопрос Q3 у владельца: потребители OpenAPI, публикация `required` для скаляров и `internal.json`.

## Результаты проверки

- Node (локально, v22): `openapi-ulid.test.mjs` и `openapi-semantics.test.mjs` — 22 теста, все прошли. Мутации golden (удалён `pattern`, `maxLength` 4095) обнаруживаются тестами.
- Обёртка сверена независимым разбором `CodeGeneratorResponse` на Python protobuf: служебные поля и не-JSON файлы побайтно прежние, добавлено ровно 62 строки `pattern`.
- Golden: diff к прежнему — только 62 добавленные строки `pattern`; `internal.json`, proto, `backend/gen`, `api/src/gen`, SQL не менялись.
- Не выполнено в среде автора (нет Go, `buf`, сети, npm-пакетов): `buf generate`, `go build/vet/test`, `openspec validate --strict`, `openapi-ts-client.test.mjs`, `contract.test.mjs`. Подтверждает CI (`Go`, `API`).
