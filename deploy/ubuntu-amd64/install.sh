#!/bin/sh
set -eu
cd "$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
sh verify-release.sh
server_ip=${1:-${SERVER_IP:-auto}}
sh scripts/generate-certs.sh "$server_ip"
if [ "$server_ip" = auto ]; then server_ip=; fi
SERVER_IP="$server_ip" docker compose up --wait --wait-timeout 150 --no-build --pull never
curl -fsS --cacert certs/ca.crt https://127.0.0.1:18086/healthz >/dev/null
docker compose ps
