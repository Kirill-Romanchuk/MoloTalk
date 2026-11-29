# Проверочный образ внутреннего mTLS-контура. Собирает тестовый бинарник
# TestProbe; прикладных production-handlers здесь нет.
FROM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder

WORKDIR /src
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN CGO_ENABLED=0 go test -c -o /out/internalrpcprobe ./internal/platform/internalrpc

FROM alpine:3.22.8@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f
COPY --from=builder /out/internalrpcprobe /usr/local/bin/internalrpcprobe
ENTRYPOINT ["/usr/local/bin/internalrpcprobe", "-test.run=TestProbe", "-test.v"]
