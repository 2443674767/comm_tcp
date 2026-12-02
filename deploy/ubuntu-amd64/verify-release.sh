#!/bin/sh
# Run inside the newly extracted package before installing or migrating.
set -eu
[ "$(uname -s)/$(uname -m)" = Linux/x86_64 ] || { echo '此部署包仅用于 Linux amd64。' >&2; exit 1; }
test -s .env || { echo '请先从 .env.example 创建 .env，并填写目标服务器的 MongoDB 和 MinIO 配置。' >&2; exit 1; }
chmod 600 .env
sha256sum -c SHA256SUMS
docker compose config --quiet
docker info >/dev/null
docker load -i images.tar
images=$(docker compose config --images)
for image in $images; do
  actual=$(docker image inspect "$image" --format '{{.Os}}/{{.Architecture}}')
  [ "$actual" = linux/amd64 ] || { echo "镜像 $image 架构为 $actual，需要 linux/amd64。" >&2; exit 1; }
done
