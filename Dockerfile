# Control-plane image. Build/test sandboxes use their own images (see --docker-image).
FROM golang:1.24 AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/tenure ./cmd/tenure

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends git ca-certificates curl \
    && rm -rf /var/lib/apt/lists/* \
    && curl -fsSL -o /usr/local/bin/bazel https://github.com/bazelbuild/bazelisk/releases/download/v1.25.0/bazelisk-linux-amd64 \
    && chmod +x /usr/local/bin/bazel \
    && useradd -m -u 10001 tenure
COPY --from=build /out/tenure /usr/local/bin/tenure
USER tenure
WORKDIR /work
ENTRYPOINT ["tenure"]
CMD ["serve", "--repo", "/work/repo"]
