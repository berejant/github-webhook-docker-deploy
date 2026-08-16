FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/github-webhook-docker-deploy \
    ./cmd/github-webhook-docker-deploy

# The docker:cli image ships the docker CLI with the compose plugin, which
# the controller invokes for pull/up against the mounted Docker socket.
FROM docker:28-cli
COPY --from=build /out/github-webhook-docker-deploy /usr/local/bin/github-webhook-docker-deploy
EXPOSE 8080
ENTRYPOINT ["github-webhook-docker-deploy"]
