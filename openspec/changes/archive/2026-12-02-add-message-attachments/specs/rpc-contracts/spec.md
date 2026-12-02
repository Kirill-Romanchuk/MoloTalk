## MODIFIED Requirements

### Requirement: Разделение публичных и внутренних сервисов

Контракт SHALL содержать 29 внешних методов в molotalk.v1 и 7 внутренних в molotalk.internal.v1. TypeScript-клиенты SHALL генерироваться только из публичного пакета. Внешние пути SHALL сохраняться. Внутренний пакет SHALL NOT импортироваться публичным.

#### Scenario: Структурная граница

- **GIVEN** определения сервисов в двух пакетах
- **WHEN** строятся дескрипторы Go и публичные дескрипторы TypeScript
- **THEN** публичный пакет содержит 29 методов, внутренний — 7, TS не содержит внутренних сервисов и публичные определения не зависят от внутренних

#### Scenario: Каталог методов

- **GIVEN** определения RPC
- **WHEN** выполняется одноразовая сверка с каталогом HLD
- **THEN** методы сохранены с приведённым распределением, а внешние пути имеют прежний вид `/molotalk.v1.<Service>/<Method>`

| Пакет | Сервис | Методы |
|---|---|---|
| molotalk.v1 | AuthService | Register, Login, RefreshToken, Logout, GetMe, UpdateProfile, ChangePassword, SearchUsers |
| molotalk.v1 | ChatService | ListChats, GetChat, CreateDirectChat, CreateGroupChat, AddGroupMember, RemoveGroupMember, LeaveGroup, SetGroupMemberRole, SendMessage, EditMessage, DeleteMessage, GetMessages, ConfirmDelivery, MarkRead, GetMessageReceipts, GetReadStates |
| molotalk.v1 | MediaService | PrepareUpload, CompleteUpload, GetAttachment, GetDownloadURL |
| molotalk.v1 | PresenceService | GetPresence |
| molotalk.internal.v1 | AuthInternalService | IntrospectSession |
| molotalk.internal.v1 | ChatInternalService | CheckChatAccess, GetUserChatIds |
| molotalk.internal.v1 | MediaInternalService | ReserveAttachments, ResolveAttachmentReservation |
| molotalk.internal.v1 | PresenceInternalService | Heartbeat, Disconnect |
