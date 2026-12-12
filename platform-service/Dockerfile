# syntax=docker/dockerfile:1
#
# One Dockerfile, one binary per deployable:
#   docker build --build-arg SERVICE=api    -t platform-api .
#   docker build --build-arg SERVICE=worker -t platform-worker .
# Both build from the same module, so a change to a shared package is
# compiled into every image that uses it.

# --- build stage --------------------------------------------------------
FROM golang:1.26-alpine AS builder
ARG SERVICE=api
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/service ./cmd/${SERVICE}

# --- runtime stage -------------------------------------------------------
# Distroless static: no shell, no package manager, runs as non-root. Migrations
# are NOT in the image — they run as main_owner from `make migrate-main`, so
# no runtime container ever holds owner credentials.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/service /service
ENTRYPOINT ["/service"]
