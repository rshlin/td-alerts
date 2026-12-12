# The HTTPS edge (Caddy) with the built desk in /srv/web. Build it from the repository root:
#   docker build -f web/Dockerfile -t td-alerts-edge:dev .
FROM --platform=$BUILDPLATFORM node:24-alpine AS build
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-fund --no-audit
COPY api /src/api
COPY design/src /src/design/src
COPY web ./
RUN npm run build

FROM caddy:2
COPY --from=build /src/web/dist /srv/web
