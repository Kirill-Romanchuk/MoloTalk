# Образы локального окружения

Документ фиксирует внешние образы Compose и Dockerfile, способ их проверки,
процедуру обновления и отката. Ссылки проверены по реестру **2026-11-29**.

## Закреплённые ссылки

Во всех ссылках используется digest **manifest index**, а не digest отдельной
архитектуры. Благодаря этому Compose и BuildKit выбирают нужную платформу из
опубликованного индекса.

| Назначение | Ссылка | Версия | Digest индекса | Платформы |
| --- | --- | --- | --- | --- |
| PostgreSQL | `postgres:17.12-alpine@sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73` | 17.12 | `sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73` | amd64, arm64 |
| Redis | `redis:8.12.0-alpine@sha256:5af80107c1eeecb484a2269b80a26d12bfa6521787da4663bd9f19f60a163483` | 8.12.0 | `sha256:5af80107c1eeecb484a2269b80a26d12bfa6521787da4663bd9f19f60a163483` | amd64, arm64 |
| NATS | `nats:2.11.17-alpine@sha256:e4bf19f15fd3218814a4e3c9e0064e1334bd8aa20d5984b9f1a0afd084f8cc00` | 2.11.17 | `sha256:e4bf19f15fd3218814a4e3c9e0064e1334bd8aa20d5984b9f1a0afd084f8cc00` | amd64, arm64 |
| MinIO server | `pgsty/minio:RELEASE.2026-08-04T00-00-00Z@sha256:b6bfe7239bfc83fb90d31612d9704d86039dd714f7904b3f1ad68f211e602372` | RELEASE.2026-08-04T00-00-00Z | `sha256:b6bfe7239bfc83fb90d31612d9704d86039dd714f7904b3f1ad68f211e602372` | amd64, arm64 |
| MinIO client | `bitnamilegacy/minio-client:2025.5.21-debian-12-r4@sha256:00dcc4e58ada0df45bb7d9ee435af98295f96c27c3c68292ce78ec700a87b511` | 2025.5.21-debian-12-r4 | `sha256:00dcc4e58ada0df45bb7d9ee435af98295f96c27c3c68292ce78ec700a87b511` | amd64, arm64 |
| Caddy | `caddy:2.10.2-alpine@sha256:4c6e91c6ed0e2fa03efd5b44747b625fec79bc9cd06ac5235a779726618e530d` | 2.10.2 | `sha256:4c6e91c6ed0e2fa03efd5b44747b625fec79bc9cd06ac5235a779726618e530d` | amd64, arm64 |
| Go builder | `golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280` | 1.27.4 | `sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280` | amd64, arm64 |
| Alpine runtime | `alpine:3.22.8@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f` | 3.22.8 | `sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f` | amd64, arm64 |
| Node builder | `node:24.22.3-alpine@sha256:116b800c3754b440ee0aa3ed2f20f5bf3d99a554bfd9adeea09ea8017f6e85f5` | 24.22.3 | `sha256:116b800c3754b440ee0aa3ed2f20f5bf3d99a554bfd9adeea09ea8017f6e85f5` | amd64, arm64 |

Все перечисленные индексы содержат `linux/amd64` и `linux/arm64`. Для
официальных образов в индексе есть и другие архитектуры; они не являются
поддерживаемой границей проекта.

Источники: Docker Official Images для PostgreSQL, Redis, NATS, Caddy, Go,
Alpine и Node; `pgsty/minio` — зеркало официального сервера MinIO;
`bitnamilegacy/minio-client` — прежний поставщик клиента `mc`.

### Где используются ссылки

- `deploy/docker-compose.yml` — PostgreSQL, Redis, NATS, MinIO и `mc`.
- `deploy/fixtures.compose.yml` — PostgreSQL.
- `deploy/tests/docker-compose.yml` — Caddy проверочного контура.
- `backend/Dockerfile` — Go builder и Alpine runtime.
- `deploy/caddy.Dockerfile` — Node builder и Caddy.
- `deploy/tests/mock/Dockerfile` и `deploy/tests/internal-rpc/Dockerfile` — Go builder и Alpine runtime.

Образ `molotalk/internal-rpc-probe:dev` собирается локально из
`deploy/tests/internal-rpc/Dockerfile`; это не внешняя ссылка.

### MinIO и mc

`pgsty/minio` — зеркало официального бинарника MinIO (репозиторий
`minio/minio` на Docker Hub больше не публикуется). `bitnamilegacy/minio-client`
оставлен прежним поставщиком клиента. Проверены entrypoint сервера, наличие
`curl` для healthcheck, запуск `mc`, создание объекта и закрытие анонимного
доступа. Совместимость проверена для пары:

- server `RELEASE.2026-08-04T00-00-00Z`;
- client `mc` `DEVELOPMENT.2025-05-21T01-59-54Z`.

## Проверка ссылок

```bash
# Человекочитаемые digest, версия и список платформ индекса
docker buildx imagetools inspect <ссылка>

# Исходный manifest index для сверки digest
docker buildx imagetools inspect --raw <ссылка> | jq .
```

Сверять нужно именно digest индекса из вывода `Digest:`. Digest отдельной
платформы из `Manifests` не подходит для `image:`/`FROM`: он привязывает
окружение к одной архитектуре.

## Проверка конфигурации, pull и build

```bash
docker compose --project-directory . --env-file .env.example \
  -f deploy/docker-compose.yml config --quiet
docker compose --project-directory . --env-file .env.example \
  -f deploy/fixtures.compose.yml config --quiet
docker compose -f deploy/tests/docker-compose.yml config --quiet
docker compose -f deploy/tests/internal-rpc/docker-compose.yml config --quiet

docker compose --project-directory . --env-file .env.example \
  -f deploy/docker-compose.yml pull
docker compose --project-directory . --env-file .env.example \
  -f deploy/docker-compose.yml build
```

`pull` проверяет внешние ссылки, `build` — базовые слои Dockerfile. Для
локальных test-образов `pull` не применяется: они собираются из Dockerfile.

## Чистый запуск

Используйте отдельное имя проекта, свободные порты и отдельный ключ Auth.
Пример для PowerShell:

```powershell
$env:HTTPS_PORT='18443'
$env:MINIO_S3_PORT='19000'
$env:AUTH_JWT_SIGNING_KEY_PATH='./reports/pin30/auth-key.pem'
docker compose --project-directory . -p pin30-cold --env-file .env.example \
  -f deploy/docker-compose.yml up --build --wait --wait-timeout 180
```

Проверки:

```bash
curl -k -s -o /dev/null -w '%{http_code}\n' --resolve localhost:18443:127.0.0.1 https://localhost:18443/
docker compose -p pin30-cold ps -a
docker compose -p pin30-cold exec -T caddy sha256sum /data/pki/authorities/local/root.crt
docker run --rm --network pin30-cold_default --entrypoint /bin/sh <mc-ссылка> -c \
  'mc alias set local http://minio:9000 molotalk molotalk-test-secret >/dev/null && mc anonymous get local/molotalk'
```

Ожидается HTTPS `200`, `migrate` и `minio-init` с кодом `0`, закрытый bucket
(`private`), HEALTHY у долго работающих сервисов. Путь к CA внутри контейнера —
`/data/pki/authorities/local/root.crt`.

## Обновление на существующих томах

Для основного контура `docker compose` ниже подразумевает флаги
`--project-directory . --env-file .env.example -f deploy/docker-compose.yml`,
если они не указаны явно.

1. Сохраните текущий набор ссылок и сделайте резервную копию:

   ```bash
   docker compose -p molotalk exec -T postgres pg_dump -U molotalk -Fc molotalk > postgres-before-update.dump
   docker compose -p molotalk cp caddy:/data/pki/authorities/local/root.crt ./caddy-root-before-update.crt
   # Объекты MinIO скопируйте через mc mirror в отдельный каталог/бакет.
   ```

2. Остановите проект **без удаления томов**:

   ```bash
   docker compose -p molotalk --env-file .env.example -f deploy/docker-compose.yml down
   ```

3. Обновите ссылки в манифестах и проверьте их по таблице выше.

4. Запустите кандидат с тем же именем проекта и теми же томами:

   ```bash
   docker compose --project-directory . -p molotalk --env-file .env.example \
     -f deploy/docker-compose.yml up --build --wait --wait-timeout 180
   ```

5. Проверьте контрольную запись, объект, bucket и отпечаток CA. Повторный
   `minio-init` должен завершиться с кодом `0`, сохранить объект и снова
   выставить `private`:

   ```bash
   docker compose -p molotalk exec -T postgres psql -U molotalk -d molotalk -c 'SELECT ...'
   docker compose -p molotalk run --rm minio-init
   ```

Остановка `down` без `-v` сохраняет именованные тома. `down -v` удаляет данные
PostgreSQL, MinIO и Caddy, включая локальный CA; используйте его только для
удаления тестового проекта.

## Откат

### Совместимый формат данных

Верните прежние ссылки в манифестах/Dockerfile, остановите проект через `down`
без `-v` и поднимите его снова. Тома и локальный CA сохраняются.

### Несовместимый формат данных

Не монтируйте новые тома поверх старых. Оставьте старый проект остановленным,
создайте отдельный проект и восстановите копии в его пустые тома:

```bash
docker compose -p molotalk-old --env-file .env.example -f deploy/docker-compose.yml down

# Пустой PostgreSQL нового проекта
docker compose --project-directory . -p molotalk-restore --env-file .env.example \
  -f deploy/docker-compose.yml up -d postgres

# Восстановление дампа в работающий сервер
docker compose -p molotalk-restore exec -T postgres \
  pg_restore -U molotalk -d molotalk --clean --if-exists < postgres-before-update.dump

# Объекты MinIO восстановите mc mirror в bucket нового проекта.
```

После восстановления проверьте запись, объект и bucket до переключения
приложения. Старые тома не удаляйте до успешной проверки.

## Границы проверки платформ

Проверка manifest подтвердила наличие `linux/amd64` и `linux/arm64` для всех
девяти ссылок. Фактический `pull`, `build` и Compose-прогоны выполнены на
`linux/amd64` (Docker Desktop, Windows). Реальный запуск на `linux/arm64` в
этой среде не выполнялся; для него подтверждён только состав manifest index.
