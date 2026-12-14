# Builds the SipFleet binary with the web UI embedded.
FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.26-alpine AS go
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /sipfleet ./cmd/sipfleet
RUN mkdir -p /data

# SIP and RTP need real addresses, so run this image with host
# networking (docker run --network host) and set SIPFLEET_SIP_HOST to the
# host's IP address that Asterisk can reach.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=go /sipfleet /sipfleet
COPY LICENSE NOTICE /licenses/
# Database and generated secret key. Mount a volume here to keep them.
COPY --from=go --chown=65532:65532 /data /data
ENV SIPFLEET_DATA_DIR=/data
VOLUME /data
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD ["/sipfleet", "healthcheck"]
ENTRYPOINT ["/sipfleet"]
