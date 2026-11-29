# Проверочный образ внутреннего mTLS-контура. Собирает тестовый бинарник
# TestProbe; прикладных production-handlers здесь нет.
FROM golang:1.27-alpine AS builder

WORKDIR /src
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN CGO_ENABLED=0 go test -c -o /out/internalrpcprobe ./internal/platform/internalrpc

FROM alpine:3.22
COPY --from=builder /out/internalrpcprobe /usr/local/bin/internalrpcprobe
ENTRYPOINT ["/usr/local/bin/internalrpcprobe", "-test.run=TestProbe", "-test.v"]
