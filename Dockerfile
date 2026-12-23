# syntax=docker/dockerfile:1

FROM node:26-trixie-slim AS web
WORKDIR /src/web
RUN npm install --global pnpm@12.30.1
COPY web/package.json web/pnpm-lock.yaml ./
RUN --mount=type=cache,id=lens-pnpm,target=/pnpm-store pnpm install --frozen-lockfile --store-dir /pnpm-store
COPY docs/site /src/docs/site
COPY web ./
RUN pnpm build

FROM golang:1.27-trixie AS server
ARG VERSION=dev
# For example -p=4 on a small machine.
ARG GOFLAGS=
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,id=lens-gomod,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY docs ./docs
COPY internal ./internal
COPY skills ./skills
COPY --from=web /src/web/dist/ ./internal/webui/dist/
RUN --mount=type=cache,id=lens-gomod,target=/go/pkg/mod --mount=type=cache,id=lens-gobuild,target=/root/.cache/go-build \
    CGO_ENABLED=1 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/lensd ./cmd/lensd

# Only the C++ runtime that DuckDB needs: no shell, no package manager.
FROM gcr.io/distroless/cc-debian13
COPY --from=server /out/lensd /usr/local/bin/lensd
ENV PATH=/usr/local/bin LENS_DATA=/data LENS_ROOT_KEY_FILE=/keys/root.key LENS_LISTEN=0.0.0.0:8080
USER 10001:10001
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=10s --start-period=60s CMD ["lensd", "healthcheck"]
ENTRYPOINT ["lensd"]
CMD ["serve"]
