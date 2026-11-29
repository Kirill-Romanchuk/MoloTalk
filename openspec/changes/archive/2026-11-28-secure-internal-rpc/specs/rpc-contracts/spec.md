# RPC Contracts Delta

## ADDED Requirements

### Requirement: Доступность внутренних Go-контрактов для backend

Сгенерированные внутренние Go-типы и Connect-адаптеры SHALL импортироваться прикладными модулями и точками сборки backend. Go-генерация SHALL сохранять имена proto-пакета, процедуры и номера полей.

#### Scenario: Использование внутреннего Go-контракта

- **GIVEN** контракты сгенерированы штатным Go-шаблоном
- **WHEN** backend подключает сгенерированную регистрацию и сгенерированного клиента внутреннего сервиса
- **THEN** оба пакета собираются, а типизированный вызов использует действующий wire-контракт

## MODIFIED Requirements

### Requirement: Авторизация в описании API

Generated OpenAPI SHALL описывать `bearerAuth` для публичных пользовательских RPC, а внутренний документ SHALL требовать `mutualTLS` для внутренних операций. Register, Login и RefreshToken SHALL иметь security без access token. Проверка OpenAPI и проверка авторизации в runtime SHALL выполняться отдельно.

#### Scenario: Security по пакетам и исключения

- **GIVEN** публичный и внутренний OpenAPI, сгенерированные со штатными base-файлами
- **WHEN** проверяется итоговый golden
- **THEN** публичные пользовательские операции наследуют `bearerAuth`, три метода без access token имеют `security: []`, а внутренний документ использует схему с типом `mutualTLS` вместо `serviceBearer`
