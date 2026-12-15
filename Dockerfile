# getmytools in one small image. Upstream MCP servers are reached over
# HTTP; a stdio server must be a program inside this image (build your own
# image FROM this one to add one).
FROM golang:1.24.9-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/getmytools ./cmd/getmytools

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata \
 && adduser -D -u 10001 gmt && mkdir -p /data && chown gmt:gmt /data
COPY --from=build /out/getmytools /usr/local/bin/getmytools
USER gmt
ENV GMT_DATA=/data GMT_SERVERS=/data/servers.json
EXPOSE 8185
HEALTHCHECK --interval=30s --timeout=5s CMD wget -qO- http://127.0.0.1:8185/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/getmytools"]
CMD ["serve"]
