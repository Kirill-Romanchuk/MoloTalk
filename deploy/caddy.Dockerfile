# Сборка веб-клиента и образ Caddy с готовой раздачей SPA.
#
# Контекст — корень репозитория: общий package-lock.json и workspaces api/web.
# Клиенту нужны сгенерированные контракты api/src/gen и их зависимости.

FROM node:24.22.3-alpine@sha256:116b800c3754b440ee0aa3ed2f20f5bf3d99a554bfd9adeea09ea8017f6e85f5 AS web

WORKDIR /src

COPY package.json package-lock.json ./
COPY api/package.json ./api/package.json
COPY web/package.json ./web/package.json
RUN npm ci

COPY api/src/gen ./api/src/gen
COPY web ./web

RUN npm run build --workspace web


FROM caddy:2.10.2-alpine@sha256:4c6e91c6ed0e2fa03efd5b44747b625fec79bc9cd06ac5235a779726618e530d

COPY deploy/Caddyfile /etc/caddy/Caddyfile
COPY --from=web /src/web/dist /srv
