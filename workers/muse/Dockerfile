FROM python:3.13-slim

WORKDIR /app

ARG MUSE_INSTALL_CHROMIUM=0

ENV PYTHONUNBUFFERED=1 \
    DEBIAN_FRONTEND=noninteractive \
    MUSE_WORKER_DRIVER=noise

RUN apt-get update && apt-get install -y --no-install-recommends \
    curl \
    ca-certificates \
    && rm -rf /var/lib/apt/lists/*

COPY workers/muse/requirements.txt workers/muse/requirements-noise.txt /app/
RUN if [ "$MUSE_INSTALL_CHROMIUM" = "1" ]; then \
      pip install --no-cache-dir -r requirements.txt && playwright install --with-deps chromium; \
    else \
      pip install --no-cache-dir -r requirements-noise.txt; \
    fi

COPY workers/muse /app/workers/muse

EXPOSE 8765

CMD ["python", "-m", "workers.muse.server", "--host", "0.0.0.0", "--port", "8765"]
