FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /agent ./cmd/agent \
    && chmod 0755 /agent

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build --chmod=0755 /agent /agent
ENV GOMEMLIMIT=200MiB \
    GOMAXPROCS=1
# Reads ARENA_HOST, ARENA_GAME_ID and ARENA_NAME from the environment
ENTRYPOINT ["/agent"]
