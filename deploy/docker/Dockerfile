# Build context is the repository root:
#   docker build -f deploy/docker/Dockerfile .

# Frontend stage: builds web/dist, which the Go binary embeds (web/embed.go).
FROM node:22-alpine AS frontend

WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

# Go build stage. Keep the Go version in step with go.mod.
FROM golang:1.25-alpine AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
COPY --from=frontend /src/web/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /pgpulse-server ./cmd/pgpulse-server/

# Runtime stage
FROM alpine:3.22

RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -H -u 10001 pgpulse

COPY --from=builder /pgpulse-server /usr/local/bin/pgpulse-server

USER pgpulse
EXPOSE 8080

# The config file is not baked into the image: mount one at this path
# (docker-compose.yml generates it from environment variables).
ENTRYPOINT ["/usr/local/bin/pgpulse-server"]
CMD ["--config", "/etc/pgpulse/pgpulse.yml"]
