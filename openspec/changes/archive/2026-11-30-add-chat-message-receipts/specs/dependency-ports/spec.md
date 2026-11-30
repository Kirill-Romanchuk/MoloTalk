# Spec Delta

## MODIFIED Requirements

### Requirement: Порты состава чата, сообщений и транзакций

Backend SHALL предоставлять следующие порты из таблицы 11 HLD.

- `ChatRepository` — `GetMembers`, `LockGroup`, `AddMember`, `ChangeOwner`.
- `MessageRepository` — `CreateOrGet`, `UpdateVersion`, `SoftDelete`, `ListRange`.
- `ReceiptRepository` — `UpsertMonotonic` для пакетного ACK по пользователю и чату, `GetSummary` для сводки и деталей автора, `GetReadStates` для доступных чатов пользователя.
- `GroupUnitOfWork` — `WithinTransaction`.

#### Scenario: Chat получает состав и транзакцию через разные порты

- **GIVEN** тестовые реализации `ChatRepository` и `GroupUnitOfWork`
- **WHEN** тестовый потребитель обращается к методам состава и вызывает `WithinTransaction` через интерфейсы
- **THEN** код компилируется с обоими портами без подключения к PostgreSQL

#### Scenario: Сообщения и подтверждения доступны модулю Chat

- **GIVEN** тестовые реализации `MessageRepository` и `ReceiptRepository`
- **WHEN** тестовый потребитель вызывает `SoftDelete` и `GetSummary` через интерфейсы
- **THEN** код компилируется без подключения к PostgreSQL, а модуль Media этих портов не требует

#### Scenario: ACK и вычисление состояний подменяются в тестах Chat

- **GIVEN** тестовая реализация `ReceiptRepository`
- **WHEN** Chat передаёт пользователя, чат, тип ACK и точный пакет ID либо запрашивает доступные ReadState пользователя
- **THEN** результат команды и ошибки хранилища проверяются без PostgreSQL и NATS
