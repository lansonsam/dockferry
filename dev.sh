#!/usr/bin/env bash
# ============================================================
#  DockFerry - 本地开发启动脚本（macOS / Linux）
#
#  用法：
#    ./dev.sh          同时启动 Go 后端和 Next 前端（默认）
#    ./dev.sh core     只启动 Go 后端
#    ./dev.sh web      只启动前端（真实模式，转发到已在运行的后端）
#    ./dev.sh mock     只启动前端（Mock 模式，不需要后端）
#
#  配置来自 conf.yaml（没有就从 conf.example.yaml 复制一份）；环境变量优先。
#  前端的转发地址和端口跟着 conf.yaml 的 addr / origin 走，两边不会配错。
#  Ctrl+C 同时停止所有进程。兼容 macOS 自带的 bash 3.2。
# ============================================================
set -euo pipefail
cd "$(dirname "$0")"

MODE="${1:-all}"
case "$MODE" in all | core | web | mock) ;; *)
    echo "用法：./dev.sh [all|core|web|mock]" >&2
    exit 1
    ;;
esac

[[ -x /usr/local/go/bin/go ]] && export PATH="/usr/local/go/bin:$PATH"
[[ -d "$HOME/go/bin" ]] && export PATH="$HOME/go/bin:$PATH"

# ---- 配置 -------------------------------------------------------
if [[ -z "${DOCKFERRY_CONFIG:-}" && ! -f conf.yaml ]]; then
    cp conf.example.yaml conf.yaml
    echo "[dev] 没有 conf.yaml，已从 conf.example.yaml 复制一份"
fi
CONF="${DOCKFERRY_CONFIG:-conf.yaml}"

# 从 YAML 里读一个顶层标量（只处理 conf.example.yaml 这种简单的 key: value）。
conf_get() {
    [[ -f "$CONF" ]] || return 0
    sed -n -E "s/^$1:[[:space:]]*['\"]?([^'\"#[:space:]]*)['\"]?.*$/\1/p" "$CONF" | head -1
}
ADDR="${DOCKFERRY_ADDR:-$(conf_get addr)}"
ADDR="${ADDR:-127.0.0.1:8080}"
ORIGIN="${DOCKFERRY_WEB_ORIGIN:-$(conf_get origin)}"
ORIGIN="${ORIGIN:-http://localhost:3000}"

# origin = 协议://主机[:端口]，前端就监听这个主机和端口。
WEB_HOST="$(echo "$ORIGIN" | sed -E 's#^[a-z]+://([^:/]+).*#\1#')"
WEB_PORT="$(echo "$ORIGIN" | sed -n -E 's#^[a-z]+://[^:/]+:([0-9]+).*#\1#p')"
WEB_PORT="${WEB_PORT:-3000}"
CORE_PORT="${ADDR##*:}"

# ---- 检查 -------------------------------------------------------
need() { command -v "$1" >/dev/null 2>&1 || { echo "[dev] 找不到 $1，请先安装" >&2; exit 1; }; }
port_busy() { lsof -nP -iTCP:"$1" -sTCP:LISTEN >/dev/null 2>&1; }

if [[ "$MODE" == all || "$MODE" == core ]]; then
    need go
    if port_busy "$CORE_PORT"; then
        echo "[dev] 端口 $CORE_PORT 已被占用（后端 addr: ${ADDR}）：" >&2
        lsof -nP -iTCP:"$CORE_PORT" -sTCP:LISTEN >&2
        exit 1
    fi
fi
if [[ "$MODE" != core ]]; then
    need npm
    if port_busy "$WEB_PORT"; then
        echo "[dev] 端口 $WEB_PORT 已被占用（前端 origin: ${ORIGIN}）：" >&2
        lsof -nP -iTCP:"$WEB_PORT" -sTCP:LISTEN >&2
        exit 1
    fi
    if [[ ! -d web/node_modules ]]; then
        echo "[dev] 首次运行，安装前端依赖（npm ci）…"
        npm --prefix web ci --no-audit --no-fund
    fi
fi

# ---- 进程管理 -----------------------------------------------------
# 每个后台任务放进自己的进程组，退出时连同子进程（next dev 的 node 等）一起结束。
set -m
PIDS=()
cleanup() {
    trap - INT TERM EXIT
    [[ ${#PIDS[@]} -eq 0 ]] && return
    echo
    echo "[dev] 正在停止…"
    for pid in ${PIDS[@]+"${PIDS[@]}"}; do kill -TERM -- "-$pid" 2>/dev/null || true; done
    for pid in ${PIDS[@]+"${PIDS[@]}"}; do wait "$pid" 2>/dev/null || true; done
    echo "[dev] 已停止"
}
trap 'cleanup; exit 130' INT TERM
trap cleanup EXIT

# 给每行输出加前缀，分清是谁打的日志。
prefix() { while IFS= read -r line; do printf '%s %s\n' "$1" "$line"; done; }

start_core() {
    echo "[dev] 编译后端…"
    go build -o bin/dockferry-dev .
    ( exec bin/dockferry-dev 2>&1 | prefix "[core]" ) &
    local pid=$!
    PIDS+=("$pid")
    # 等后端就绪，前端第一次请求就能连上。
    for _ in $(seq 1 50); do
        curl -fsS -o /dev/null "http://$ADDR/healthz" 2>/dev/null && return 0
        if ! kill -0 "$pid" 2>/dev/null; then
            echo "[dev] 后端启动失败，见上面的 [core] 输出" >&2
            exit 1
        fi
        sleep 0.2
    done
    echo "[dev] 后端 10 秒内没有就绪（http://$ADDR/healthz），继续启动前端" >&2
}

start_web() {
    local mock="$1"
    (
        cd web
        if [[ "$mock" == 1 ]]; then
            export NEXT_PUBLIC_USE_MOCK=1
            unset GATEWAY_CORE_URL
        else
            export NEXT_PUBLIC_USE_MOCK=0 GATEWAY_CORE_URL="http://$ADDR"
        fi
        exec npm run dev -- --hostname "$WEB_HOST" --port "$WEB_PORT" 2>&1 | prefix "[web] "
    ) &
    PIDS+=("$!")
}

case "$MODE" in
    all)  start_core; start_web 0 ;;
    core) start_core ;;
    web)  start_web 0 ;;
    mock) start_web 1 ;;
esac

echo "[dev] ------------------------------------------------------------"
[[ "$MODE" == all || "$MODE" == core ]] && echo "[dev] 后端    http://$ADDR"
if [[ "$MODE" != core ]]; then
    echo "[dev] 面板    $ORIGIN$([[ "$MODE" == mock ]] && echo '（Mock 模式）')"
    [[ "$MODE" != mock ]] && echo "[dev] 调试台  $ORIGIN/api/v1/_debug（需要 conf.yaml 里 dev: true）"
fi
echo "[dev] 按 Ctrl+C 停止"
echo "[dev] ------------------------------------------------------------"

# 任何一个进程退出（比如后端崩了）就把其他的也停掉。
while true; do
    for pid in ${PIDS[@]+"${PIDS[@]}"}; do
        if ! kill -0 "$pid" 2>/dev/null; then
            echo "[dev] 有进程退出了，停止全部" >&2
            exit 1
        fi
    done
    sleep 1
done
