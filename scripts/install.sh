#!/usr/bin/env bash
set -euo pipefail

COMPOSE_FILE="docker-compose.yml"

if [[ ! -f "$COMPOSE_FILE" ]]; then
    echo "Compose file not found: $COMPOSE_FILE"
    exit 1
fi

if [[ ! -f config.yaml ]]; then
    cp config.example.yaml config.yaml
    echo "Created config.yaml from config.example.yaml"
fi

docker compose pull
docker compose up -d
