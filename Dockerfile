# AUREX server. Data and the socket for clients in /data. Clients elsewhere use port 7878,
# where nobody can log in until a token is created.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /aurex-cli ./cmd/aurex-cli

FROM alpine:3
LABEL org.opencontainers.image.source="https://github.com/sahil0017/aurex" \
      org.opencontainers.image.description="AUREX, a database for AI agents" \
      org.opencontainers.image.licenses="Apache-2.0"
RUN adduser -D -u 1000 aurex && mkdir /data && chown aurex /data
COPY --from=build /aurex-cli /usr/local/bin/aurex-cli
COPY LICENSE /usr/share/licenses/aurex/LICENSE
USER aurex
VOLUME /data
EXPOSE 7878
CMD ["aurex-cli", "-db", "/data", "-listen", ":7878", "serve"]
