# --- build stage: go-sqlite3 needs CGO ---
FROM golang:1.27-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /out/whatsapp-bridge .

# --- runtime stage ---
FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/whatsapp-bridge /usr/local/bin/whatsapp-bridge
# The bridge writes to ./store (session db, messages db, downloaded media).
# /data is a volume shared with the MCP server so file paths match in both containers.
WORKDIR /data
EXPOSE 8080
ENTRYPOINT ["whatsapp-bridge"]
