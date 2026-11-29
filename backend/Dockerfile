# Сборка пяти процессов из одного Go-модуля. Версия builder подобрана под
# backend/go.mod (go 1.27) и фиксируется тегом образа.
FROM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder

WORKDIR /src

# Сначала манифесты модуля: слой кешируется, пока не изменились зависимости.
COPY backend/go.mod backend/go.sum ./
RUN go mod download

COPY backend/ ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/...

# Общая основа итоговых образов: непривилегированный пользователь и средство
# HTTP-проверки, которое использует healthcheck Compose.
FROM alpine:3.22.8@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f AS runtime
RUN command -v wget >/dev/null
RUN adduser -D -u 10001 -h /app app
WORKDIR /app
USER app

FROM runtime AS auth
COPY --from=builder /out/auth /app/bin/auth
EXPOSE 8081
ENTRYPOINT ["/app/bin/auth"]

FROM runtime AS chat
COPY --from=builder /out/chat /app/bin/chat
EXPOSE 8082
ENTRYPOINT ["/app/bin/chat"]

FROM runtime AS media
COPY --from=builder /out/media /app/bin/media
EXPOSE 8083
ENTRYPOINT ["/app/bin/media"]

FROM runtime AS presence
COPY --from=builder /out/presence /app/bin/presence
EXPOSE 8084
ENTRYPOINT ["/app/bin/presence"]

FROM runtime AS gateway
COPY --from=builder /out/gateway /app/bin/gateway
EXPOSE 8085
ENTRYPOINT ["/app/bin/gateway"]

FROM runtime AS migrate
COPY --from=builder /out/migrate /app/bin/migrate
ENTRYPOINT ["/app/bin/migrate"]

FROM runtime AS fixtures
COPY --from=builder /out/fixtures /app/bin/fixtures
ENTRYPOINT ["/app/bin/fixtures"]
