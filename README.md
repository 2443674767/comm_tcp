# 邻语 · 局域网聊天室

邻语是一个用 Go 和 Vue 3 编写的局域网聊天室。手机和电脑通过浏览器访问同一个 HTTPS 地址，即可在频道里发消息、分享文件或加入音视频通话。注册账号还可以互加好友，在不同设备上继续一对一文字私聊。

## 进入聊天室

| 入口 | 使用方式 |
| --- | --- |
| 游客进入 | 输入昵称即可参与频道聊天、上传文件和通话。同名游客各自拥有独立会话。 |
| 注册账号 / 账号登录 | 用户名唯一，可使用 2–24 个字母、汉字、数字、下划线或连字符。密码可自由填写或留空。空密码账号只需知道用户名即可登录。 |
| 好友与私聊 | 在「好友」中输入完整用户名发送申请。对方可在下次登录时接受或拒绝。双方成为好友后即可私聊。删除好友会关闭私聊入口，重新互加后可查看原有记录。 |

频道支持文字、可预览的照片和最长 120 秒的录音。每个频道最多 5 人同时参加实时语音或视频通话，可以跨频道邀请在线用户。聊天历史支持分页读取和断线补齐。

## 架构与存储

Vue 3 页面由 Nginx 提供。Nginx 将 API、媒体和 WebSocket 请求转发给 Go 服务，实时通话由 Go 的 Pion WebRTC 服务转发。

| 存储位置 | 内容 |
| --- | --- |
| MongoDB 数据库 `comm_tcp` | 账号和密码哈希、会话、频道、频道消息、好友申请与关系、私聊记录，以及文件的名称、大小、上传进度、状态和到期时间 |
| MinIO 桶 `comm-tcp` 的 `public/files/` | 频道分享的文件，登录后从频道下载 |
| `public/media/` | 频道照片和录音，随聊天历史长期保存 |
| `private/files/` | 私有分享文件。收到链接的人可在有效期内下载，无需登录 |
| `private/uploads/` | 续传用的临时分片，最后一次活动超过 24 小时后清理 |

MinIO 桶保持私有，由 Go 检查频道会话或分享链接后提供内容。分享文件最大 **4 GiB**，按 4 MiB 分片上传。默认从上传完成时起保存 **30 天**，可选 **1–365 天**。到期后停止接受新的下载请求，后台每分钟清理过期对象。「管理文件」使用当前浏览器的独立管理凭证，换设备登录账号后，好友和私聊会同步，文件管理权限仍属于原浏览器。

## 从源码部署

准备好 Docker、Docker Compose v2、OpenSSL 和可访问的 MinIO 服务。Compose 会启动 `frontend`、`chat` 和 `mongo` 三个服务，并复用已有的 MinIO。Ubuntu 还需 `iproute2`，以非 root 用户生成证书时需安装 `acl`。

**1. 在项目根目录准备配置。**

```sh
cp -n .env.example .env
chmod 600 .env
```

编辑 `.env`，设置以下变量。

| 变量 | 用途 |
| --- | --- |
| `MONGO_ROOT_PASSWORD`、`MONGO_APP_PASSWORD` | 分别设置 MongoDB 管理员和应用用户的密码。可分别运行 `openssl rand -hex 24` 生成。 |
| `MONGO_IMAGE`、`MONGO_DATABASE` | 默认使用 `mongo:latest` 和 `comm_tcp`。需要固定版本时可填写镜像摘要。 |
| `MINIO_ENDPOINT`、`MINIO_SECURE` | 默认 `127.0.0.1:9000`。地址填写主机和端口，使用 TLS 时将 `MINIO_SECURE` 设为 `true`。 |
| `MINIO_ACCESS_KEY`、`MINIO_SECRET_KEY`、`MINIO_BUCKET` | 填写有权访问该桶的 MinIO 凭据。桶名默认 `comm-tcp`，桶不存在时应用会尝试创建。 |

MinIO 凭据需要桶级权限 `s3:GetBucketLocation`、`s3:GetBucketPolicy`、`s3:ListBucket`、`s3:ListBucketMultipartUploads`，以及对象级权限 `s3:GetObject`、`s3:PutObject`、`s3:DeleteObject`、`s3:ListMultipartUploadParts`、`s3:AbortMultipartUpload`。需要应用建桶时再授予 `s3:CreateBucket`。

**2. 选择部署平台。**

在 **Ubuntu / Linux** 上，脚本会检测局域网 IPv4 地址、生成证书并启动服务。多网卡主机也可以把指定的 IPv4 地址作为脚本的第一个参数。

```sh
docker compose pull mongo
sh scripts/deploy.sh
```

在 **macOS / Docker Desktop** 上，在 `.env` 增加 `COMPOSE_FILE=compose.yaml:compose.desktop.yaml`，并将 `SERVER_IP` 设为 Mac 的实际局域网 IPv4 地址。容器默认通过 `host.docker.internal:9000` 访问宿主机 MinIO，可用 `DESKTOP_MINIO_ENDPOINT` 修改。生成的证书需覆盖客户端将要访问的地址。

```sh
sh scripts/generate-certs.sh
docker compose pull mongo
docker compose up -d --build --wait
```

**3. 验证服务并连接设备。**

```sh
docker compose ps
curl --cacert certs/ca.crt https://127.0.0.1:18086/healthz
```

健康检查应返回 `{"status":"ok"}`。将公开证书 `certs/ca.crt` 复制到客户端并安装为受信任的根证书，私钥留在服务器。iOS 安装描述文件后还需在「设置 → 通用 → 关于本机 → 证书信任设置」开启完全信任。用系统浏览器打开 `https://<部署主机的局域网IP>:18086`，按需授予麦克风或摄像头权限。本机可访问 `https://localhost:18086`。

| 端口 | 用途 |
| --- | --- |
| TCP 18086 | HTTPS 页面、文件传输、WebSocket 与通话协商 |
| UDP 18087 | WebRTC 音视频主通道 |
| TCP 18085 | 浏览器支持时使用的 ICE-TCP 备用通道 |

## 停止、恢复与备份

```sh
docker compose stop          # 停止聊天室，保留容器和数据库卷
docker compose start         # 恢复已有容器
docker compose logs -f chat  # 查看后端日志
```

备份时先停止聊天室写入，在同一时间点备份 MongoDB 的 `comm_tcp` 数据库和 MinIO 的 `comm-tcp` 桶，另行保管 `.env` 与 `certs/`。恢复时配套还原数据库和对象。重新部署时复用原 CA，可沿用客户端已有的证书信任。

### 从旧版 SQLite 迁移

停止旧版写入，准备完整旧数据目录，包括 `chat.db`、已有的 WAL 文件、`audio/` 和 `files/`。在新部署目录配置好 MongoDB 与 MinIO，保持新聊天室停止，执行以下命令，将示例路径替换为实际的旧数据目录。

```sh
docker compose build chat
docker compose up -d --wait mongo
docker compose run --rm --no-deps --user "$(id -u):$(id -g)" \
  -v /absolute/path/to/old/data:/legacy:ro chat migrate /legacy
```

若旧目录仅 root 可读，将上面的 `--user` 值改为 `0:0`。迁移会校验文件内容，输出频道、消息、会话、文件及字节数。核对后再启动新服务。保留原目录和证书，以便回滚。

### Ubuntu amd64 离线安装

在可联网且支持 Docker Buildx 的构建机上运行 `python3 scripts/package-ubuntu-amd64.py`，可在 `dist/` 生成包含前端、后端和 MongoDB 镜像的离线包。只需要源码包时加 `--source-only`。离线目标机需要 Docker Compose 和可访问的 MinIO。

将离线包解压到独立目录，在该目录按上文准备 `.env`。首次安装运行 `sh install.sh`。从旧 `lan-chat` 项目的 `/data` 命名卷升级时，运行 `sh upgrade.sh /旧部署目录`。升级脚本会备份旧数据和配置、复用原证书，并在迁移完成后切换服务。若需回滚，在新目录运行 `docker compose stop`，再到旧目录运行 `docker compose start`。切换后新增的记录和文件仍保存在新版 MongoDB 和 MinIO 中。

## 本地开发与测试

后端入口在 `cmd/lanchat/`，聊天、好友、MinIO 和 MongoDB 的实现位于 `internal/chat/`，音视频转发位于 `internal/voice/`，Vue 页面在 `frontend/src/`。本地开发需要 Go 1.24.6+、Node.js 22.12+，集成测试还使用 Python 3 和 Docker。

配置好可从宿主机访问的 MinIO 和数据库凭据后，在项目根目录启动 MongoDB 和 Go API。

```sh
docker compose up -d --wait mongo
set -a
. ./.env
set +a
go run ./cmd/lanchat
```

在另一个终端启动前端，打开 `http://127.0.0.1:5173`。Vite 会把 API 和 WebSocket 请求代理到 `127.0.0.1:18084`。

```sh
npm ci --prefix frontend
npm --prefix frontend run dev -- --host 127.0.0.1
```

以下命令使用独立的临时 MongoDB 和 MinIO 容器运行集成测试及浏览器测试。

```sh
python3 scripts/with-test-storage.py sh -ec 'TEST_MINIO=1 TEST_MONGODB_URI="$MONGO_URI" go test -race -count=1 ./...'
npm ci
npm ci --prefix frontend
npx playwright install chromium
npm test
```
