FROM golang:1.27-trixie AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
# SQLite takes a minute to compile, so cache it separately from this project
RUN go build -tags fts5 github.com/mattn/go-sqlite3
COPY . .
RUN go build -tags fts5 -o /search .

FROM debian:trixie-slim
RUN apt-get update \
	&& apt-get install -y --no-install-recommends ca-certificates pandoc poppler-utils python3 \
	&& rm -rf /var/lib/apt/lists/*
# The date pins the versions of its dependencies
RUN --mount=from=ghcr.io/astral-sh/uv:0.13.4,source=/uv,target=/bin/uv \
	UV_TOOL_DIR=/opt/uv UV_TOOL_BIN_DIR=/usr/local/bin UV_PYTHON=/usr/bin/python3 \
	uv tool install --no-cache --exclude-newer 2026-12-20 mastodon-archive==1.4.9
COPY --from=build /search /usr/local/bin/search
WORKDIR /app
ENTRYPOINT ["search"]
