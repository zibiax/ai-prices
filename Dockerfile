# Pure-Go build (modernc SQLite, no cgo), so the binary is cross-compiled on the
# runner's own platform and only the final stage is per-architecture.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build

ARG TARGETOS TARGETARCH

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY *.go ./
COPY web ./web
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /ai-prices .

FROM debian:bookworm-slim

# Copied rather than apt-installed, so this stage has no RUN step.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/

WORKDIR /app
COPY --from=build /ai-prices ./ai-prices

ENV DB_PATH=/app/data/prices.db \
    ADDR=:5090 \
    TZ=Europe/Stockholm \
    SCRAPE_HOURS=7,19
VOLUME ["/app/data"]
EXPOSE 5090

CMD ["./ai-prices"]
