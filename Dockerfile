# syntax=docker/dockerfile:1
# td-alerts image (default target) and the local Twelve Data stub (--target tdstub).
#
#   docker build -t td-alerts:dev .
#   docker build --target tdstub --build-context samples="$(realpath testdata/twelvedata)" -t td-alerts-stub:dev .
#
# The stub image bakes in the recorded samples, which are git-ignored (testdata/README.md): it is for
# local testing only (scripts/k8s-local.sh) and is never pushed. The samples come in through the named
# build context `samples`, so the main image never sees them and .dockerignore can exclude testdata/.

FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ENV CGO_ENABLED=0
RUN go build -trimpath -ldflags="-s -w" -o /out/td-alerts ./cmd/td-alerts \
 && go build -trimpath -ldflags="-s -w" -o /out/tdstub ./cmd/tdstub

FROM gcr.io/distroless/static-debian12:nonroot AS tdstub
COPY --from=build /out/tdstub /tdstub
COPY --from=samples / /samples
EXPOSE 8099
ENTRYPOINT ["/tdstub", "-addr", "0.0.0.0:8099", "-data", "/samples"]

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/td-alerts /td-alerts
ENV HTTP_ADDR=0.0.0.0:10000 \
    DB_PATH=/data/td-alerts.db
EXPOSE 10000
ENTRYPOINT ["/td-alerts", "serve"]
