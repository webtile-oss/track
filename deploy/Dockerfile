# syntax=docker/dockerfile:1

ARG GO_VERSION=1.27
ARG DEBIAN_IMAGE=debian:bookworm-slim

FROM golang:${GO_VERSION}-bookworm AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown

RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/webtile-oss/track/internal/version.Version=${VERSION} -X github.com/webtile-oss/track/internal/version.Commit=${COMMIT} -X github.com/webtile-oss/track/internal/version.Date=${DATE}" \
    -o /out/webtile-track ./cmd/webtile-track

FROM ${DEBIAN_IMAGE}

RUN apt-get update && \
    apt-get install -y --no-install-recommends \
      ca-certificates \
      curl && \
    rm -rf /var/lib/apt/lists/*

COPY --from=builder /out/webtile-track /usr/local/bin/webtile-track

RUN groupadd --system --gid 10001 webtile && \
    useradd --system --uid 10001 --gid webtile --create-home --home-dir /home/webtile webtile && \
    mkdir -p /home/webtile/.cache/webtile/track /home/webtile/.local/share/webtile/track && \
    chown -R webtile:webtile /home/webtile

USER webtile
WORKDIR /home/webtile

ENV HOME=/home/webtile

EXPOSE 4245

# A non-loopback listen address (0.0.0.0:4245) requires WEBTILE_TRACK_AUTH_TOKEN (or --auth-token);
# otherwise webtile-track serve exits with a configuration error. GET /healthz does not require Bearer auth.
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD ["curl", "-fsS", "http://127.0.0.1:4245/healthz"]

ENTRYPOINT ["/usr/local/bin/webtile-track"]
CMD ["serve", "--listen", "0.0.0.0:4245"]
