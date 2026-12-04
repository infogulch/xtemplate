# Pin the Go minor version to match the toolchain pinned in go.mod and
# .config/mise/config.toml. Floating to a newer Go (via golang:1-alpine) can
# change net/http behavior across build targets; Go 1.26's ServeMux, for
# example, answers a missing trailing slash with 307 instead of 301.
FROM golang:1.26-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

ARG LDFLAGS
ARG TARGETOS=linux
ARG TARGETARCH=amd64

COPY app ./app/
COPY cmd ./cmd/
COPY internal ./internal/
COPY plugins ./plugins/
COPY controllers ./controllers/
COPY *.go ./
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 \
    GOOS=${TARGETOS} \
    GOARCH=${TARGETARCH} \
    go build -ldflags="${LDFLAGS} -X 'github.com/infogulch/xtemplate/app.defaultListenAddress=0.0.0.0:80'" -o /build/xtemplate ./cmd/xtemplate

###

FROM alpine:3.21 AS dist

RUN apk add --no-cache git tzdata ca-certificates

ENV USER=appuser
ENV UID=10001
RUN adduser \
    --disabled-password \
    --gecos "" \
    --home "/nonexistent" \
    --shell "/sbin/nologin" \
    --no-create-home \
    --uid "${UID}" \
    "${USER}" \
    && mkdir -p /app \
    && chown "${USER}:${USER}" /app

WORKDIR /app
USER $USER:$USER
EXPOSE 80

COPY --from=build /build/xtemplate /app/xtemplate

ENTRYPOINT ["/app/xtemplate"]

###

FROM dist AS test

COPY --chown=$USER:$USER ./test/templates /app/templates/
COPY --chown=$USER:$USER ./test/data /app/data/
COPY --chown=$USER:$USER ./test/migrations /app/migrations/
COPY --chown=$USER:$USER ./test/config.json /app/

USER root:root
RUN mkdir -p /app/dataw && chown "${USER}:${USER}" /app/dataw
USER $USER:$USER

VOLUME /app/dataw

RUN ["/app/xtemplate", "--version"]

WORKDIR /app

CMD ["--log-level", "-4", "--config-file", "config.json"]

###

FROM dist AS final
