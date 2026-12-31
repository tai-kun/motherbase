# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM node:24.24.0-bookworm-slim@sha256:57701ab7c5e907b8a28c043c4ae5dad66156fc2016bc05602f07d688cf2c0202 AS web
RUN npm install -g pnpm@12.29.0 --ignore-scripts --no-audit --no-fund
WORKDIR /src
COPY package.json pnpm-workspace.yaml pnpm-lock.yaml ./
COPY packages/api/package.json ./packages/api/
COPY apps/web/package.json ./apps/web/
RUN pnpm install --frozen-lockfile --ignore-scripts
COPY . .
RUN pnpm --filter @motherbase/api run build
RUN pnpm --filter @motherbase/web run build

FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS go
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY . .
COPY --from=web /src/internal/webui/dist ./internal/webui/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/motherbase ./cmd/motherbase
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/mb ./cmd/mb

FROM --platform=$BUILDPLATFORM node:24.24.0-bookworm-slim@sha256:57701ab7c5e907b8a28c043c4ae5dad66156fc2016bc05602f07d688cf2c0202 AS workerd
# npm rejects packages whose os/cpu do not match the build host when cross-extracting.
ARG TARGETARCH
RUN case "$TARGETARCH" in \
      amd64) workerd_pkg="@cloudflare/workerd-linux-64" ;; \
      arm64) workerd_pkg="@cloudflare/workerd-linux-arm64" ;; \
      *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
    esac \
    && npm install --prefix /workerd --ignore-scripts --no-audit --no-fund --force "${workerd_pkg}@1.20261217.1" \
    && mkdir -p /out/licenses/workerd \
    && cp "/workerd/node_modules/${workerd_pkg}/bin/workerd" /out/workerd \
    && cp "/workerd/node_modules/${workerd_pkg}/package.json" /out/licenses/workerd/package.json \
    && cp "/workerd/node_modules/${workerd_pkg}/README.md" /out/licenses/workerd/README.md

FROM node:24.24.0-bookworm-slim@sha256:57701ab7c5e907b8a28c043c4ae5dad66156fc2016bc05602f07d688cf2c0202
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && rm -rf /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/corepack /opt/yarn-v1.22.22 \
    && rm -f /usr/local/bin/npm /usr/local/bin/npx /usr/local/bin/yarn /usr/local/bin/yarnpkg /usr/local/bin/corepack /usr/local/bin/docker-entrypoint.sh \
    && mkdir -p /var/lib/motherbase /usr/share/licenses/motherbase/workerd /usr/share/licenses/motherbase/sqlite-vec \
    && chown 1000:1000 /var/lib/motherbase \
    && chmod 0700 /var/lib/motherbase
LABEL org.opencontainers.image.title="MotherBase" \
      org.opencontainers.image.description="Integrated data and runtime platform" \
      org.opencontainers.image.source="https://github.com/tai-kun/motherbase" \
      org.opencontainers.image.licenses="MIT"
COPY --from=go /out/motherbase /usr/local/bin/motherbase
COPY --from=go /out/mb /usr/local/bin/mb
COPY --from=workerd /out/workerd /usr/local/bin/workerd
COPY --from=workerd /out/licenses/workerd/ /usr/share/licenses/motherbase/workerd/
COPY LICENSE NOTICE /usr/share/licenses/motherbase/
COPY third_party/licenses/ /usr/share/licenses/motherbase/third_party/
COPY third_party/sqlite-vec/LICENSE-MIT third_party/sqlite-vec/LICENSE-APACHE third_party/sqlite-vec/NOTICE third_party/sqlite-vec/README.md third_party/sqlite-vec/SQLITE-NOTICE.md /usr/share/licenses/motherbase/sqlite-vec/
RUN chmod 0755 /usr/local/bin/motherbase /usr/local/bin/mb /usr/local/bin/workerd \
    && chmod -R a+rX,go-w /usr/share/licenses/motherbase
ENV MOTHERBASE_DATA_DIR=/var/lib/motherbase
EXPOSE 8080 8082 8443
USER 1000:1000
WORKDIR /var/lib/motherbase
ENTRYPOINT ["/usr/local/bin/motherbase"]
CMD ["control"]
