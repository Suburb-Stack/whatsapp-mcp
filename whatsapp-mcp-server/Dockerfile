FROM ghcr.io/astral-sh/uv:python3.11-bookworm-slim

# ffmpeg is needed to convert audio to opus/ogg for voice messages
RUN apt-get update \
 && apt-get install -y --no-install-recommends ffmpeg \
 && rm -rf /var/lib/apt/lists/*

ENV UV_COMPILE_BYTECODE=1 UV_LINK_MODE=copy PYTHONUNBUFFERED=1
WORKDIR /app
COPY pyproject.toml uv.lock .python-version ./
RUN uv sync --frozen --no-dev --no-install-project
COPY . .

ENV PATH="/app/.venv/bin:$PATH" \
    MCP_TRANSPORT=streamable-http \
    MCP_HOST=0.0.0.0 \
    MCP_PORT=8000 \
    MESSAGES_DB_PATH=/data/store/messages.db \
    WHATSAPP_API_BASE_URL=http://whatsapp-bridge:8080/api \
    TMPDIR=/data/tmp

EXPOSE 8000
# TMPDIR lives on the shared volume so converted audio files are readable by the bridge
CMD ["sh", "-c", "mkdir -p \"$TMPDIR\" && exec python main.py"]
