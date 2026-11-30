# The one image: pw core, pw runner and pw doctor run. Build: make image.
# Versions come from versions.env through build args.
ARG GO_VERSION=1.27.4
ARG BASE_IMAGE=node:22.23.5-bookworm-slim
FROM golang:${GO_VERSION}-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG COMMIT=none
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" -o /pw ./cmd/pw

FROM ${BASE_IMAGE}
ARG CLAUDE_CODE_VERSION=2.1.311
ENV DISABLE_AUTOUPDATER=1 CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1
RUN apt-get update && apt-get install -y --no-install-recommends python3 git ca-certificates procps \
 && rm -rf /var/lib/apt/lists/* \
 && npm install -g @anthropic-ai/claude-code@${CLAUDE_CODE_VERSION} && npm cache clean --force \
 && groupadd -g 1001 runner && useradd -m -u 1001 -g runner -s /usr/sbin/nologin runner \
 && groupadd -g 1002 agent && useradd -m -u 1002 -g agent -s /usr/sbin/nologin agent \
 && groupadd -g 1003 watch && useradd -m -u 1003 -g watch -s /usr/sbin/nologin watch \
 && install -d -m 700 /pw-src && install -d -m 755 /town-rw
COPY --from=build /pw /usr/local/bin/pw
COPY assets/entry.sh /usr/local/bin/entry.sh
ENTRYPOINT ["/usr/local/bin/entry.sh"]
CMD ["version"]
