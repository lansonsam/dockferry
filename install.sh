#!/usr/bin/env bash
# DockFerry 一键安装 / 升级 / 卸载（Linux amd64 + Docker）。
#   安装或升级：curl -fsSL https://raw.githubusercontent.com/lansonsam/dockferry/main/install.sh | sudo bash
#   国内网络：  curl -fsSL https://ghfast.top/https://raw.githubusercontent.com/lansonsam/dockferry/main/install.sh | sudo bash
#   指定版本：  ... | sudo DOCKFERRY_VERSION=1.0.0 bash
#   卸载：      ... | sudo bash -s -- uninstall        （保留数据目录；加 --purge 一起删除）
# 安装时会询问这台机器的内网地址（例如 192.168.1.10），局域网其他机器用 http://<该地址>:3088 访问面板。
# 可选环境变量：DOCKFERRY_DIR（默认 /opt/dockferry）、DOCKFERRY_VERSION（默认 latest）、
#               DOCKFERRY_HOST（内网地址，设置后不再询问；多个用逗号分隔，例如再加 Tailscale 地址）、
#               DOCKFERRY_REGISTRY（ghcr 或 dockerhub；默认自动判断：连不上 GitHub 时用 Docker Hub，
#               国内可配合 Docker 的 registry-mirrors 加速——registry-mirrors 只对 Docker Hub 生效）。
set -euo pipefail

DIR="${DOCKFERRY_DIR:-/opt/dockferry}"
VERSION="${DOCKFERRY_VERSION:-}"
HOST="${DOCKFERRY_HOST:-}"
REGISTRY="${DOCKFERRY_REGISTRY:-}"
PORT=3088

say()  { printf '\033[1;32m[dockferry]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[dockferry] 警告：\033[0m%s\n' "$*" >&2; }
die()  { printf '\033[1;31m[dockferry] 错误：\033[0m%s\n' "$*" >&2; exit 1; }

compose() { docker compose --project-directory "$DIR" -f "$DIR/compose.yaml" "$@"; }

check_env() {
  [[ "$(uname -s)" == "Linux" ]] || die "只支持 Linux（需要宿主机 nftables 和策略路由）"
  [[ "$(uname -m)" == "x86_64" ]] || die "目前只提供 amd64 镜像，当前架构 $(uname -m)"
  [[ $EUID -eq 0 ]] || die "需要 root 运行（sudo bash）"
  command -v docker >/dev/null || die "没有找到 docker，先安装 Docker Engine 28 或更新版本"
  docker info >/dev/null 2>&1 || die "无法连接 Docker 守护进程"
  docker compose version >/dev/null 2>&1 || die "没有 docker compose 插件"
  local ver major
  ver="$(docker version --format '{{.Server.Version}}' 2>/dev/null || echo 0)"
  major="${ver%%.*}"
  [[ "$major" =~ ^[0-9]+$ ]] && (( major >= 28 )) || die "Docker 版本 $ver 太旧，需要 28 或更新（容器默认网关优先级 gw-priority）"
  if ! grep -qw nft_tproxy /proc/modules 2>/dev/null; then
    modprobe nft_tproxy 2>/dev/null || modinfo nft_tproxy >/dev/null 2>&1 \
      || warn "没有检测到内核模块 nft_tproxy，透明代理可能无法工作（面板「诊断」页会给出详情）"
  fi
  local p
  for p in 3088 18090 19090 1053; do
    if command -v ss >/dev/null && ss -lntuH 2>/dev/null | awk '{print $5}' | grep -qE "[:.]$p\$"; then
      if ! compose ps -q 2>/dev/null | grep -q .; then
        warn "端口 $p 已被占用，DockFerry 可能启动失败"
      fi
    fi
  done
}

write_files() {
  mkdir -p "$DIR/data"
  write_compose
  # .env：保留已有设置，只覆盖本次显式传入的值
  touch "$DIR/.env"
  set_env DOCKFERRY_DATA "$DIR/data" keep
  set_env DOCKFERRY_VERSION "${VERSION:-latest}" "$([[ -n $VERSION ]] && echo force || echo keep)"
  if [[ -n "$REGISTRY" ]] || ! grep -q '^DOCKFERRY_IMAGE_PREFIX=' "$DIR/.env"; then
    set_env DOCKFERRY_IMAGE_PREFIX "$(image_prefix)" force
  fi
  if [[ -n "$HOST" ]] || ! grep -q '^DOCKFERRY_WEB_ORIGIN=' "$DIR/.env"; then
    ask_host
    set_env DOCKFERRY_WEB_ORIGIN "$(origins_for "$HOST")" force
  fi
  chmod 0600 "$DIR/.env"
}

# image_prefix：镜像仓库。ghcr.io 在国内拉取很慢，连不上 GitHub 时改用 Docker Hub（可走 registry-mirrors）。
image_prefix() {
  case "${REGISTRY:-auto}" in
    ghcr) echo ghcr.io/lansonsam ;;
    dockerhub) echo docker.io/lansonsam ;;
    auto)
      if curl -fsS -m 5 -o /dev/null https://raw.githubusercontent.com/lansonsam/dockferry/main/install.sh 2>/dev/null; then
        echo ghcr.io/lansonsam
      else
        say "连不上 GitHub，改用 Docker Hub 镜像（建议在 /etc/docker/daemon.json 配置 registry-mirrors 加速）" >&2
        echo docker.io/lansonsam
      fi ;;
    *) die "DOCKFERRY_REGISTRY 只能是 ghcr 或 dockerhub" ;;
  esac
}

# write_compose：compose.yaml 直接写在脚本里，安装时不需要再从 GitHub 下载文件。
write_compose() {
  cat >"$DIR/compose.yaml" <<'YAML'
# DockFerry 部署（由 install.sh 生成，重新运行脚本会覆盖；个性化设置写在同目录的 .env）。
#   core：控制面 + sing-box 子进程；要改宿主机 nftables / ip rule，所以 host 网络 + NET_ADMIN，
#         挂 docker.sock 管理 dockferry-net 和容器接入。API 只监听 127.0.0.1:18090。
#   web ：面板，监听 0.0.0.0:3088，局域网其他机器用 http://<内网地址>:3088 访问。
# .env：DOCKFERRY_VERSION、DOCKFERRY_IMAGE_PREFIX、DOCKFERRY_DATA、
#       DOCKFERRY_WEB_ORIGIN（逗号分隔；http 只允许 localhost 和内网 IP），改完 docker compose up -d 生效。
name: dockferry
services:
  core:
    image: ${DOCKFERRY_IMAGE_PREFIX:-ghcr.io/lansonsam}/dockferry-core:${DOCKFERRY_VERSION:-latest}
    network_mode: host
    cap_add: [NET_ADMIN, NET_RAW]
    restart: unless-stopped
    environment:
      DOCKFERRY_WEB_ORIGIN: ${DOCKFERRY_WEB_ORIGIN:-http://localhost:3088}
    volumes:
      - ${DOCKFERRY_DATA:-/opt/dockferry/data}:/data
      - /var/run/docker.sock:/var/run/docker.sock
    stop_grace_period: 15s
  web:
    image: ${DOCKFERRY_IMAGE_PREFIX:-ghcr.io/lansonsam}/dockferry-web:${DOCKFERRY_VERSION:-latest}
    network_mode: host
    restart: unless-stopped
    depends_on: [core]
YAML
  chmod 0644 "$DIR/compose.yaml"
}

# ask_host：没通过 DOCKFERRY_HOST 指定时，从终端读用户输入的内网地址（curl | bash 时 stdin 是脚本，所以读 /dev/tty）。
ask_host() {
  local guess
  guess="$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<NF;i++) if($i=="src"){print $(i+1); exit}}')"
  while [[ -z "$HOST" ]]; do
    if [[ ! -r /dev/tty ]]; then
      die "无法交互输入，请用 DOCKFERRY_HOST=<这台机器的内网地址> 指定"
    fi
    printf '这台机器的内网地址（局域网其他机器用它访问面板）%s：' "${guess:+[回车使用 $guess] }" >/dev/tty
    read -r HOST </dev/tty || true
    HOST="${HOST:-$guess}"
  done
  local h
  for h in ${HOST//,/ }; do
    valid_ip "$h" || die "$h 不是本机 / 内网 IPv4 地址（10.x、172.16–31.x、192.168.x、Tailscale 100.64–127.x）"
  done
}

valid_ip() {
  local IFS=. a b c d
  [[ "$1" =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}$ ]] || return 1
  read -r a b c d <<<"$1"
  (( a <= 255 && b <= 255 && c <= 255 && d <= 255 )) || return 1
  (( a == 10 || a == 127 )) && return 0
  (( a == 172 && b >= 16 && b <= 31 )) && return 0
  (( a == 192 && b == 168 )) && return 0
  (( a == 100 && b >= 64 && b <= 127 )) && return 0
  return 1
}

# origins_for "ip1,ip2"：localhost 加上每个内网地址，作为 core 允许的浏览器来源。
origins_for() {
  local out="http://localhost:$PORT" h
  for h in ${1//,/ }; do out+=",http://$h:$PORT"; done
  printf '%s' "$out"
}

# set_env KEY VALUE keep|force：keep 时已有就不改
set_env() {
  local k="$1" v="$2" mode="$3"
  if grep -q "^$k=" "$DIR/.env"; then
    [[ "$mode" == force ]] || return 0
    sed -i "/^$k=/d" "$DIR/.env"
  fi
  printf '%s=%s\n' "$k" "$v" >>"$DIR/.env"
}

install_or_upgrade() {
  check_env
  write_files
  say "拉取镜像 $(grep '^DOCKFERRY_IMAGE_PREFIX=' "$DIR/.env" | cut -d= -f2)/dockferry-*:$(grep '^DOCKFERRY_VERSION=' "$DIR/.env" | cut -d= -f2)"
  compose pull
  compose up -d --remove-orphans
  local i
  for i in $(seq 1 30); do
    if curl -fsS -o /dev/null http://127.0.0.1:18090/api/v1/version 2>/dev/null; then break; fi
    sleep 1
  done
  curl -fsS -o /dev/null http://127.0.0.1:18090/api/v1/version 2>/dev/null \
    || warn "core 30 秒内没有就绪，查看日志：docker compose --project-directory $DIR logs core"
  local origins u
  origins="$(grep '^DOCKFERRY_WEB_ORIGIN=' "$DIR/.env" | cut -d= -f2-)"
  printf '\nDockFerry 已启动，安装目录 %s，数据在 %s/data。\n在局域网内的浏览器打开：\n\n' "$DIR" "$DIR"
  for u in ${origins//,/ }; do printf '  %s\n' "$u"; done
  cat <<MSG

首次进入按向导创建管理员。面板走明文 HTTP，只应在可信的局域网 / Tailscale 内访问，
不要把 $PORT 端口暴露到公网（需要公网访问请在前面放 HTTPS 反向代理，并把地址加进 .env 的 DOCKFERRY_WEB_ORIGIN）。
更换内网地址：sudo DOCKFERRY_HOST=<新地址> bash install.sh
升级：重新运行本脚本。  日志：docker compose --project-directory $DIR logs -f
MSG
}

uninstall() {
  [[ $EUID -eq 0 ]] || die "需要 root 运行（sudo bash）"
  if [[ -f "$DIR/compose.yaml" ]]; then
    say "停止并删除 DockFerry 容器"
    local img
    img="$(compose config --images 2>/dev/null | grep dockferry-core | head -n1 || true)"
    compose down
    # core 退出时故意不撤规则（fail-closed，接入的容器不会绕过代理直连），卸载时才清理。
    # 只删本项目的 nftables 表 inet dockferry、优先级 5100 上本项目的 fwmark 规则和路由表 233。
    if [[ -n "$img" ]]; then
      say "清理 DockFerry 的 nftables 表和策略路由"
      docker run --rm --network host --cap-add NET_ADMIN --entrypoint sh "$img" -c '
        nft delete table inet dockferry 2>/dev/null || true
        while ip -4 rule show priority 5100 | grep -q "fwmark 0x1d0.* lookup 233"; do
          ip -4 rule del priority 5100 fwmark 0x1d0 lookup 233 || break
        done
        ip -4 route flush table 233 2>/dev/null || true' || warn "清理规则失败，可手动执行：nft delete table inet dockferry"
    fi
  fi
  if [[ "${1:-}" == "--purge" ]]; then
    rm -rf "$DIR"
    say "已删除 $DIR"
  else
    say "数据保留在 $DIR/data；彻底删除请加 --purge"
  fi
  say "dockferry-net 网络和已接入的容器没有删除，如不再需要请手动处理"
}

case "${1:-install}" in
  install|upgrade) install_or_upgrade ;;
  uninstall) shift; uninstall "${1:-}" ;;
  *) die "未知命令 $1（install | uninstall [--purge]）" ;;
esac
