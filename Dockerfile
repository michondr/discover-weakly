# --- build stage ---
FROM golang:1.22-alpine AS build
WORKDIR /src

# No external dependencies, but keep the standard layering for cacheability.
COPY go.mod ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/sync .

# --- runtime stage ---
FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata

COPY --from=build /out/sync /app/sync

ENV TZ=Europe/Prague \
    HEALTH_ADDR=:8080
EXPOSE 8080

# Uses the binary itself as the probe so no curl/wget is required in the image.
HEALTHCHECK --interval=60s --timeout=10s --start-period=20s --retries=3 \
    CMD ["/app/sync", "--healthcheck"]

ENTRYPOINT ["/app/sync"]
