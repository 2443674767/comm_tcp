#!/bin/sh
# Stage the new deployment separately. The previous compose, container, volume
# and certificates remain available for rollback.
set -eu
umask 077
package_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
[ "$#" = 1 ] || { echo '用法：sh upgrade.sh /原离线部署目录' >&2; exit 1; }
old=$(CDPATH= cd -- "$1" && pwd)
[ "$old" != "$package_dir" ] || { echo '请在独立目录解压新版。' >&2; exit 1; }
cd "$package_dir"
sh verify-release.sh
[ -z "$(docker compose ps --status running -q chat)" ] || { echo '新版后端正在运行，请先核实目标部署。' >&2; exit 1; }
for file in compose.yaml certs/server.crt certs/server.key certs/ca.crt; do
  test -s "$old/$file" || { echo "旧部署缺少 $file" >&2; exit 1; }
done
cd "$old"
cid=$(docker compose ps -aq chat)
[ -n "$cid" ] || { echo '未找到旧 chat 容器。' >&2; exit 1; }
project=$(docker inspect --format '{{index .Config.Labels "com.docker.compose.project"}}' "$cid")
[ "$project" = lan-chat ] || { echo "旧项目名 $project 不匹配 lan-chat，请核实路径。" >&2; exit 1; }
volume=$(docker inspect --format '{{range .Mounts}}{{if and (eq .Destination "/data") (eq .Type "volume")}}{{.Name}}{{end}}{{end}}' "$cid")
case "$volume" in ''|*[!a-zA-Z0-9_.-]*) echo '无法确认旧 /data 命名卷。' >&2; exit 1;; esac
if [ -e "$package_dir/certs" ]; then
  diff -qr "$old/certs" "$package_dir/certs" >/dev/null || { echo '新版目录已有其他证书，请使用独立部署目录。' >&2; exit 1; }
else
  cp -a "$old/certs" "$package_dir/certs"
fi
backup="$old/backups/$(date +%Y%m%d-%H%M%S)-$$"
mkdir -p "$backup"
cp -a compose.yaml certs "$backup/"
if [ -f .env ]; then cp -a .env "$backup/.env"; fi
docker inspect --format '{{.Image}}' "$cid" > "$backup/image-id.txt"
docker tag "$(cat "$backup/image-id.txt")" "lan-chat:rollback-$(basename "$backup")"
printf '%s\n' "$volume" > "$backup/data-volume.txt"
running=$(docker inspect --format '{{.State.Running}}' "$cid")
phase=backup
cleanup() {
  status=$?
  trap - 0
  if [ "$status" -ne 0 ]; then
    if [ "$phase" = backup ] && [ "$running" = true ]; then
      (cd "$old" && docker compose start chat) || true
    elif [ "$phase" = cutover ]; then
      (cd "$package_dir" && docker compose stop frontend chat) || true
    fi
    echo "升级未完成。旧配置、卷和备份保留在 ${old}；请按升级说明重试或回滚。备份：$backup" >&2
  fi
  exit "$status"
}
trap cleanup 0
trap 'exit 130' INT
trap 'exit 143' TERM
docker compose stop chat
docker cp "$cid:/data" "$backup/data"
test -s "$backup/data/chat.db"
phase=migrate
cd "$package_dir"
docker compose up -d --wait --wait-timeout 150 --no-build --pull never mongo
# Legacy files were created by the old container's root user with mode 0600.
# The source is read-only; the migration makes its own writable SQLite snapshot.
docker compose run --rm --no-deps --user 0:0 -v "$volume:/legacy:ro" chat migrate /legacy
phase=cutover
docker compose up --wait --wait-timeout 150 --no-build --pull never
curl -fsS --cacert certs/ca.crt https://127.0.0.1:18086/healthz >/dev/null
trap - 0 INT TERM
docker compose ps
printf '升级完成。新版运行目录：%s\n旧数据卷：%s\n备份：%s\n' "$package_dir" "$volume" "$backup"
