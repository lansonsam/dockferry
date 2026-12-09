#!/usr/bin/env bash
# DockFerry 部署脚本：本机交叉编译 core、构建 Next standalone，传到目标机构建镜像并启动。
#
# 用法：deploy/deploy.sh [ssh 主机，默认 nas]
#   SINGBOX=/path/on/remote/sing-box   目标机上 sing-box（linux/amd64）的路径，默认 /opt/dockferry/sing-box
#   PROXY=http://127.0.0.1:7890         本机代理：经 ssh -R 反向隧道给目标机构建时 apk 用（目标机直连不了外网时）
#   SKIP_WEB=1                          不重新构建前端（复用上次的产物）
#
# 目标机目录：/opt/dockferry/{compose.yaml,data/,build/}。数据在 data/，重新部署不会动它。
set -euo pipefail
cd "$(dirname "$0")/.."

HOST="${1:-nas}"
REMOTE=/opt/dockferry
SINGBOX="${SINGBOX:-$REMOTE/sing-box}"
PROXY="${PROXY:-http://127.0.0.1:7890}"
TUNNEL_PORT=17891
STAGE=deploy/.stage

rm -rf "$STAGE" && mkdir -p "$STAGE/core" "$STAGE/web"

echo "[1/4] 编译 dockferry-core（linux/amd64）"
PKG="dockferry.local/core/internal/buildinfo"
COMMIT="$(git rev-parse HEAD 2>/dev/null || echo unknown)"
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath \
  -ldflags "-s -w -X ${PKG}.Commit=${COMMIT} -X ${PKG}.BuildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  -o "$STAGE/core/dockferry-core" .
cp deploy/core.Dockerfile "$STAGE/core/Dockerfile"

echo "[2/4] 构建前端（Next standalone）"
if [[ "${SKIP_WEB:-}" != "1" ]]; then
  NEXT_PUBLIC_USE_MOCK=0 GATEWAY_CORE_URL=http://127.0.0.1:18090 npm --prefix web run build
fi
SA=web/.next/standalone
[[ -f "$SA/server.js" ]] || { echo "找不到 $SA/server.js，standalone 构建失败？" >&2; exit 1; }
mkdir -p "$STAGE/web/web/.next"
cp -r "$SA/." "$STAGE/web/web/"
cp -r web/.next/static "$STAGE/web/web/.next/static"
[[ -d web/public ]] && cp -r web/public "$STAGE/web/web/public"
rm -f "$STAGE/web/web/.env" "$STAGE/web/web/.env."* # 不把本机 env 文件带进镜像
cp deploy/web.Dockerfile "$STAGE/web/Dockerfile"
cp deploy/compose.yaml "$STAGE/compose.yaml"

echo "[3/4] 传到 $HOST:$REMOTE/build"
ssh "$HOST" "mkdir -p $REMOTE/build $REMOTE/data && rm -rf $REMOTE/build/core $REMOTE/build/web"
tar -C "$STAGE" -czf - core web compose.yaml | ssh "$HOST" "tar -C $REMOTE/build -xzf -"

echo "[4/4] 构建镜像并启动"
# 反向隧道：目标机 127.0.0.1:$TUNNEL_PORT → 本机代理，只在本次 ssh 会话期间存在。
ssh -R "$TUNNEL_PORT:${PROXY#http://}" "$HOST" bash -s -- "$REMOTE" "$SINGBOX" "$TUNNEL_PORT" <<'REMOTE_SCRIPT'
set -euo pipefail
REMOTE="$1" SINGBOX="$2" PORT="$3"
P="http://127.0.0.1:$PORT"
[[ -x "$SINGBOX" ]] || { echo "目标机上没有 sing-box：$SINGBOX" >&2; exit 1; }
cp "$SINGBOX" "$REMOTE/build/core/sing-box"
cd "$REMOTE/build"
docker build --network host --build-arg HTTP_PROXY="$P" --build-arg HTTPS_PROXY="$P" -t dockferry-core:local core
docker build --network host --build-arg HTTP_PROXY="$P" --build-arg HTTPS_PROXY="$P" -t dockferry-web:local web
cp compose.yaml "$REMOTE/compose.yaml"
cd "$REMOTE"
docker compose up -d --force-recreate
docker compose ps
REMOTE_SCRIPT
echo "完成。访问：ssh -L 3088:127.0.0.1:3088 $HOST，然后浏览器打开 http://localhost:3088"
