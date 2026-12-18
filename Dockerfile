# SPA build. The image has no Node, so `bun --bun` forces bun's runtime.
FROM oven/bun:1.4.5-alpine AS web
WORKDIR /web
COPY web/package.json web/bun.lock ./
RUN bun install --frozen-lockfile
COPY web/ .
RUN bun --bun run build
RUN test -f dist/app/index.html

FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# After `COPY . .` (.dockerignore keeps the host's web/dist/app out), before `go build` embeds it.
COPY --from=web /web/dist/app ./web/dist/app
RUN CGO_ENABLED=0 go build -o /out/azurecostmap ./cmd/azurecostmap

FROM gcr.io/distroless/static-debian13:nonroot
WORKDIR /
COPY --from=build /out/azurecostmap /azurecostmap
USER nonroot
ENTRYPOINT ["/azurecostmap"]
# The binary's own default listens on loopback only, which is unreachable from outside
# the container; bind all interfaces here (publish the port on loopback at `docker run`).
CMD ["serve", "--addr", ":8080"]
