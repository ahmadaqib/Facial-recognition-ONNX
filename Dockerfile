# syntax=docker/dockerfile:1
# Multi-arch (linux/amd64, linux/arm64). Models and ONNX Runtime are downloaded at build time and
# verified by SHA-256; the runtime image has no compiler, curl or shell tools beyond Debian slim.
#
#   docker build -t face-verify .
#   docker run -p 8080:8080 -e DATABASE_URL=postgres://user:pass@db:5432/facerecog -e API_TOKEN=... face-verify

ARG ORT_VERSION=1.32.0

FROM node:22-bookworm-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.26-bookworm AS build
ARG ORT_VERSION
ARG TARGETARCH
ARG ORT_SHA256_X64=bb169b7e374731730d2ae406fb39de7be4b315f413a9132efe896261c31bb503
ARG ORT_SHA256_AARCH64=81a46251dd90da4122f4b9ceb4433f836fbc79ee1eddffca7c09033af81a1939
WORKDIR /src
RUN set -eu; \
    case "${TARGETARCH:-amd64}" in \
      amd64) a=x64; sum=$ORT_SHA256_X64 ;; \
      arm64) a=aarch64; sum=$ORT_SHA256_AARCH64 ;; \
      *) echo "unsupported arch $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /tmp/ort.tgz "https://github.com/microsoft/onnxruntime/releases/download/v${ORT_VERSION}/onnxruntime-linux-${a}-${ORT_VERSION}.tgz"; \
    echo "$sum  /tmp/ort.tgz" | sha256sum -c -; \
    tar -xzf /tmp/ort.tgz -C /opt; \
    mv "/opt/onnxruntime-linux-${a}-${ORT_VERSION}" /opt/onnxruntime; \
    rm /tmp/ort.tgz

COPY models/SHA256SUMS models/
COPY scripts/download_models.sh scripts/
RUN ./scripts/download_models.sh

COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
COPY migrations migrations
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 10001 --home-dir /app --shell /usr/sbin/nologin app \
 && mkdir -p /app/data && chown app /app/data
WORKDIR /app
COPY --from=build /opt/onnxruntime/lib/libonnxruntime.so* /opt/onnxruntime/lib/libonnxruntime_providers_shared.so /opt/onnxruntime/lib/
COPY --from=build /src/models/*.onnx /app/models/
COPY --from=build /out/server /app/server
COPY --from=web /src/web/dist /app/web
ENV ORT_LIB=/opt/onnxruntime/lib/libonnxruntime.so \
    MODELS_DIR=/app/models \
    WEB_DIR=/app/web \
    PORT=8080
USER app
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 CMD ["/app/server", "healthcheck"]
ENTRYPOINT ["/app/server"]
