# syntax=docker/dockerfile:1

# Stage 1: Build the Go application on the build host's native platform and
# cross-compile for the target platform (no QEMU emulation of the compiler)
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder

ARG TARGETOS
ARG TARGETARCH

WORKDIR /app

# Copy go.mod and go.sum to download dependencies first
COPY go.mod go.sum ./
RUN go mod download

# Copy the rest of the source code
COPY . .

# Build the application
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -o main .

# Stage 2: Create the final image
FROM alpine:3.24

WORKDIR /app

# Install runtime packages and create an unprivileged application user.
RUN apk add --no-cache tzdata \
    && addgroup -S app \
    && adduser -S -G app app

# Copy the built binary from the builder stage
COPY --from=builder /app/main .
COPY entrypoint.sh ./entrypoint.sh

# Copy migrations
COPY migrations ./migrations

# Ensure entrypoint is executable
RUN chmod +x ./entrypoint.sh

USER app

# Expose port 8080 to the outside world
EXPOSE 8080

# Liveness only: /healthcheck does not touch the database; busybox provides wget.
HEALTHCHECK --interval=30s --timeout=3s --start-period=20s --retries=3 \
    CMD wget -q -O /dev/null "http://127.0.0.1:${PORT:-8080}/healthcheck" || exit 1

# Optional migration can be toggled via RUN_MIGRATION=true
ENTRYPOINT ["./entrypoint.sh"]
