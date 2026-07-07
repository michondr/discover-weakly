# --- build stage ---
FROM golang:1.23-alpine AS build
WORKDIR /src

# Cache module downloads separately from the source.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/sync .

# --- runtime stage ---
FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata

COPY --from=build /out/sync /app/sync

ENV TZ=Europe/Prague \
    LISTEN_ADDR=:8080
EXPOSE 8080

# Uses the binary itself as the probe so no curl/wget is required in the image.
HEALTHCHECK --interval=60s --timeout=10s --start-period=20s --retries=3 \
    CMD ["/app/sync", "--healthcheck"]

ENTRYPOINT ["/app/sync"]
