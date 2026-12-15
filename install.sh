#!/usr/bin/env bash
# DockFerry · Linux amd64 单机管理。管道模式的询问只读控制终端。
set -euo pipefail
umask 077
DIR=${DOCKFERRY_DIR:-/opt/dockferry}
VERSION=${DOCKFERRY_VERSION:-}
HOST=${DOCKFERRY_HOST:-}
REGISTRY=${DOCKFERRY_REGISTRY:-}
PORT=${DOCKFERRY_PORT:-}
cmd= yes= purge= backup= resume= tmp= step_no=0
blue= cyan= green= red= gold= reset=
if [[ -t 0 && -t 1 && -t 2 && -z ${NO_COLOR+x} && ${TERM:-dumb} != dumb ]]; then
  blue=$'\e[34m' cyan=$'\e[36m' green=$'\e[32m' red=$'\e[31m' gold=$'\e[33m' reset=$'\e[0m'
  case ${COLORTERM:-}:$TERM in
    truecolor:*|24bit:*) blue=$'\e[38;2;98;150;255m' cyan=$'\e[38;2;51;226;202m' ;;
    *256color*) blue=$'\e[38;5;69m' cyan=$'\e[38;5;80m' ;;
  esac
fi
banner() {
  printf '%s  +----   __|__   ----+  %sDockFerry%s\n' "$blue" "$cyan" "$reset"
  printf '%s  ~~~~~ \\_____/ ~~~~~~  %sGateway  /  CLI%s\n' "$cyan" "$blue" "$reset"
}
step() { ((++step_no)); printf '%s[%02d] ▸%s %s\n' "$blue" "$step_no" "$reset" "$*"; }
ok() { printf '%s✓%s %s\n' "$green" "$reset" "$*"; }
warn() { printf '%s!%s %s\n' "$gold" "$reset" "$*" >&2; }
die() { printf '%s✗%s %s\n' "$red" "$reset" "$*" >&2; exit 1; }
usage() {
  banner
  cat <<'HELP'
用法  bash install.sh [命令] [选项]    无参终端打开菜单，管道默认安装或更新
  install                安装，已有部署则更新
  update | upgrade       备份并更新，默认沿用原标签
  doctor | diagnose      只读诊断，FAIL 时退出码为 1
  status                 状态与查看日志的命令
  uninstall | remove     卸载，默认保留配置、数据和备份
  help | -h | --help     帮助

  --dir PATH             DOCKFERRY_DIR       /opt/dockferry
  --host IP[,IP]         DOCKFERRY_HOST      内网 IPv4，可含 Tailscale
  --port PORT            DOCKFERRY_PORT      面板端口，默认 3088
  --version TAG          DOCKFERRY_VERSION   新装默认 latest
  --registry NAME        DOCKFERRY_REGISTRY  auto | ghcr | dockerhub
  -y | --yes             跳过询问，非交互卸载必须提供
  --purge                卸载时同时删除本目录下受管 data，保留备份
保留本脚本后可随时运行 sudo bash install.sh doctor
HELP
}
menu() {
  banner
  printf '%s  1  安装 DockFerry     2  更新 DockFerry\n  3  系统诊断           4  卸载 DockFerry\n  5  查看状态与日志     0  退出%s\n' "$cyan" "$reset"
  read -rp '选择 [0-5] › ' choice || exit 0
  case $choice in
    1) cmd=install ;; 2) cmd=update ;; 3) cmd=doctor ;;
    4) cmd=uninstall ;; 5) cmd=status ;; 0) exit 0 ;; *) die "无效选项" ;;
  esac
}
if [[ $# == 0 && -t 0 && -t 1 ]]; then menu; fi
while (($#)); do
  case $1 in
    help|-h|--help) usage; exit 0 ;;
    install|upgrade|update|remove|uninstall|doctor|diagnose|status)
      [[ -z $cmd ]] || die "只能指定一个命令"; cmd=$1 ;;
    --yes|-y) yes=1 ;;
    --purge) purge=1 ;;
    --dir|--host|--port|--version|--registry)
      [[ -n ${2:-} && $2 != -* ]] || die "$1 缺少参数"
      case $1 in
        --dir) DIR=$2 ;; --host) HOST=$2 ;; --port) PORT=$2 ;;
        --version) VERSION=$2 ;; --registry) REGISTRY=$2 ;;
      esac
      shift ;;
    *) die "未知参数，请查看 --help" ;;
  esac
  shift
done
cmd=${cmd:-install}
[[ -z $purge || $cmd == uninstall || $cmd == remove ]] || die "--purge 仅用于卸载"
[[ $DIR =~ ^/[a-zA-Z0-9_./-]+$ && /$DIR/ != */../* && /$DIR/ != */./* ]] || die "请指定规范的绝对目录"
DIR=${DIR%/}
[[ -n $DIR && $DIR != *//* && $DIR != / ]] || die "目录不安全"
[[ -z $VERSION || $VERSION =~ ^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$ ]] || die "镜像标签无效"
case $REGISTRY in ''|auto|ghcr|dockerhub) ;; *) die "镜像源应为 auto、ghcr 或 dockerhub" ;; esac
envfile="$DIR/.env"
yaml="$DIR/compose.yaml"
get() { if [[ -r $envfile ]]; then sed -n "s/^$1=//p" "$envfile" | tail -n 1; fi; }
oldport=$(get DOCKFERRY_PORT)
oldport=${oldport:-3088}
PORT=${PORT:-$oldport}
for p in "$PORT" "$oldport"; do
  [[ $p =~ ^[1-9][0-9]{0,4}$ && $p -le 65535 ]] || die "端口应为 1–65535"
done
valid_ip() {
  local IFS=. a b c d
  [[ $1 =~ ^(0|[1-9][0-9]{0,2})(\.(0|[1-9][0-9]{0,2})){3}$ ]] || return 1
  read -r a b c d <<<"$1"
  (( a <= 255 && b <= 255 && c <= 255 && d <= 255 )) || return 1
  (( a == 10 || a == 127 || (a == 172 && b >= 16 && b <= 31) ||
     (a == 192 && b == 168) || (a == 100 && b >= 64 && b <= 127) ))
}
origins() {
  local h
  local -a hosts
  [[ $HOST != *, && $HOST != ,* && $HOST != *,,* ]] || die "地址列表无效"
  IFS=, read -ra hosts <<<"$HOST"
  origin="http://localhost:$PORT"
  for h in "${hosts[@]}"; do
    valid_ip "$h" || die "需要本机、内网或 Tailscale IPv4"
    origin+=",http://$h:$PORT"
  done
}
if [[ -n $HOST ]]; then origins; fi
# 只让指定目录的 .env 参与插值，避免调用环境意外换库。
unset DOCKFERRY_VERSION DOCKFERRY_DATA DOCKFERRY_IMAGE_PREFIX DOCKFERRY_PORT DOCKFERRY_WEB_ORIGIN
compose() { docker compose --project-directory "$DIR" --env-file "$envfile" -p dockferry -f "$yaml" "$@"; }
has() { command -v "$1" >/dev/null 2>&1; }
probe() { curl --noproxy '*' -fsS -o /dev/null -m 3 "http://127.0.0.1:$1/$2" 2>/dev/null; }
ready() { probe 18090 healthz && probe "$PORT" api/v1/version; }
listens() { ss -H -lntu 2>/dev/null | awk -v p="$1" '$5 ~ (":" p "$") {found=1} END {exit !found}'; }
engine=$(docker version --format '{{.Server.Version}}' 2>/dev/null || :)
plugin=$(docker compose version --short 2>/dev/null || :)
platform="$(uname -s) $(uname -m)"
engine_ok() { [[ $engine =~ ^([0-9]+)\. && ${BASH_REMATCH[1]} -ge 28 ]]; }
plugin_ok() { [[ $plugin =~ ^v?([0-9]+)\. && ${BASH_REMATCH[1]} -ge 2 ]]; }
network() { docker network inspect -f "$1" dockferry-net 2>/dev/null; }
managed() { [[ $(network '{{index .Labels "dockferry.managed"}}') == true ]]; }
report() {
  local color=$green
  case $1 in FAIL) color=$red; ((++failures)) ;; WARN) color=$gold; ((++warnings)) ;; esac
  printf '%s%-5s%s │ %s\n' "$color" "$1" "$reset" "$2"
}
containers() {
  local service state
  for service in core web; do
    if state=$(docker inspect --type container -f '{{.State.Status}} 重启={{.RestartCount}} 健康={{if .State.Health}}{{.State.Health.Status}}{{else}}未配置{{end}} 镜像={{.Config.Image}}' "dockferry-$service-1" 2>/dev/null); then
      case $state in
        *unhealthy*|exited*|dead*) report FAIL "$service $state，检查服务日志" ;;
        'running 重启=0 '*) report PASS "$service $state" ;;
        *) report WARN "$service $state，检查启动记录" ;;
      esac
    else report FAIL "$service 未找到，检查 Docker 权限及安装目录"; fi
  done
}
doctor() {
  local failures=0 warnings=0 p free rules routes br cc count
  banner
  [[ $platform == 'Linux x86_64' ]] && report PASS "$platform / $(uname -r)" || report FAIL "$platform / $(uname -r)，需要 Linux amd64"
  engine_ok && report PASS "Docker $engine" || report FAIL "Docker ${engine:-不可达}，检查权限及 Engine 28+"
  plugin_ok && report PASS "Compose $plugin" || report FAIL "Compose ${plugin:-不可用}，请安装 v2+ 插件"
  containers
  free=$(df -Pk "$DIR" 2>/dev/null | awk 'NR==2 {print $4}' || :)
  if [[ $free =~ ^[0-9]+$ && $free -ge 1048576 ]]; then report PASS "安装分区剩余 $((free/1024)) MiB"
  else report WARN "检查 $DIR 是否存在且至少有 1 GiB 可用"; fi
  if managed; then
    br=$(network '{{index .Options "com.docker.network.bridge.name"}}') || br=
    [[ $br == df0 && -d /sys/class/net/df0 ]] && report PASS "dockferry-net / df0" || report WARN "核对代理网桥 ${br:-未知} 和 df0"
    network '{{range .IPAM.Config}}子网 {{.Subnet}}  网关 {{.Gateway}}{{println}}{{end}}接入 {{range .Containers}}{{.Name}} {{else}}无{{end}}' || report WARN "请刷新网络状态"
  else report WARN "未发现受管 dockferry-net，请检查网关是否已初始化"; fi
  [[ -c /dev/net/tun ]] && report PASS "/dev/net/tun" || report WARN "未发现 TUN，按需检查模块，TPROXY 不依赖 TUN"
  for p in nft iptables; do
    has "$p" && report PASS "$p 可用" || report WARN "宿主机缺少 $p，可检查 core 内的 nft"
  done
  grep -qx 1 /proc/sys/net/ipv4/ip_forward 2>/dev/null && report PASS "IPv4 转发" || report WARN "核对 net.ipv4.ip_forward"
  if has ss; then
    for p in "$PORT" 18090 19090 1053 17893; do
      listens "$p" && report PASS "监听 $p" || report WARN "$p 未监听，检查自定义端口及内核状态"
    done
  else report WARN "请安装 iproute2 以检查端口"; fi
  if has dig; then
    if dig +time=2 +tries=1 +short @127.0.0.1 -p 1053 example.org A | grep -E '^[0-9]+\.' >/dev/null; then
      report PASS "DNS 1053 解析 example.org"
    else report WARN "核对 DNS 前端监听地址及上游"; fi
  else report WARN "请安装 dig 后复测 DNS"; fi
  if probe "$PORT" api/v1/health; then report PASS "面板 /api/v1/health"
  else report WARN "面板 /api/v1/health 不可用，旧版或未注册时参考下项"; fi
  ready && report PASS "core /healthz 与面板 /api/v1/version" || report FAIL "检查 curl、访问控制及 core/web 日志"
  if rules=$(ip -4 rule show 2>/dev/null); then
    routes=$(ip -4 route show table 52 2>/dev/null || :)
    count=$(awk -F: '$1+0>=5210 && $1+0<=5270 {n++} END{print n+0}' <<<"$rules")
    if [[ $count == 0 && -z $routes && ! -d /sys/class/net/tailscale0 ]]; then report PASS "未检测到 Tailscale 路由"
    elif [[ -n $routes ]] && awk '/^(5210|5230|5250|5270):/ {a[$1]=1} /^5270:.*lookup 52( |$)/ {ok=1} END{exit !(length(a)==4 && ok)}' <<<"$rules"; then
      report PASS "Tailscale 常规四条规则及表 52 路由存在"
    else report WARN "Tailscale 5210–5270 或表 52 与常规布局不同，请核对 tailscaled"; fi
  else report WARN "无法读取 ip rule，请检查 iproute2"; fi
  cc=$(cat /proc/sys/net/ipv4/tcp_congestion_control 2>/dev/null || :)
  case $cc in cubic) report WARN "TCP cubic，可按需评估 BBR，不会自动修改" ;;
    '') report WARN "无法读取 TCP 拥塞控制" ;; *) report PASS "TCP $cc" ;; esac
  printf '诊断完成  WARN %d  FAIL %d  ·  %ds\n' "$warnings" "$failures" "$SECONDS"
  ((failures == 0))
}
status() {
  local failures=0 warnings=0
  banner
  containers
  printf '目录  %s\n日志  sudo docker compose --project-directory %q -f %q logs --tail 80 core web\n' "$DIR" "$DIR" "$yaml"
  ((failures == 0))
}
preflight() {
  [[ $platform == 'Linux x86_64' ]] || die "需要 Linux amd64"
  [[ $EUID == 0 ]] || die "请使用 sudo bash"
  engine_ok || die "请检查 Docker 连接和权限，需要 Engine 28+"
  plugin_ok || die "需要 Docker Compose v2+"
  [[ $(realpath -m -- "$DIR") == "$DIR" && ! -L $envfile && ! -L $yaml && ! -L $DIR/data ]] || die "拒绝非规范路径或符号链接"
  [[ $(docker context inspect --format '{{.Endpoints.docker.Host}}') == unix:///var/run/docker.sock &&
     ${DOCKER_HOST:-unix:///var/run/docker.sock} == unix:///var/run/docker.sock ]] || die "仅支持本机默认 Docker socket"
  has flock || die "请安装 util-linux 的 flock"
  exec 9>/run/dockferry-install.lock
  flock -n 9 || die "已有管理任务运行中"
  ok "$platform · Docker $engine · Compose $plugin"
}
# 只管理安装脚本创建的双服务项目。禁止同名项目跨目录重建。
check_project() {
  local id ids where svc mount
  ids=$(docker ps -aq --filter label=com.docker.compose.project=dockferry)
  for id in $ids; do
    where=$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project.working_dir"}}' "$id")
    svc=$(docker inspect -f '{{index .Config.Labels "com.docker.compose.service"}}' "$id")
    [[ $where == "$DIR" && ( $svc == core || $svc == web ) && -f $yaml ]] || die "存在其他同名项目，请核对 --dir"
    if [[ $svc == core ]]; then
      mount=$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Source}}{{end}}{{end}}' "$id")
      [[ $mount == "$DIR/data" ]] || die "实际数据挂载不符，请手动备份并管理自定义部署"
    fi
  done
}
existing() {
  [[ -f $yaml && -f $envfile && -d $DIR/data ]] || die "找不到完整安装，请核对 --dir"
  grep -qx 'name: dockferry' "$yaml" && grep -Fq '${DOCKFERRY_DATA:-/opt/dockferry/data}:/data' "$yaml" &&
    [[ $(get DOCKFERRY_DATA) == "$DIR/data" ]] || die "无法确认安装目录和数据归属"
  compose config -q || die "Compose 配置无效"
  [[ $(compose config --services | sort | paste -sd, -) == core,web ]] || die "仅支持标准双服务部署"
  [[ $(compose config --images | grep -Ec '^(ghcr.io|docker.io)/lansonsam/dockferry-(core|web):') == 2 ]] || die "非标准镜像，请手动管理"
}
write_compose() {
  cat >"$yaml" <<'YAML'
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
    environment:
      PORT: "${DOCKFERRY_PORT:-3088}"
YAML
}
put() {
  sed -i "/^$1=/d" "$tmp"
  printf '%s=%s\n' "$1" "$2" >>"$tmp"
}
cleanup() {
  local rc=$?
  if [[ -n $resume ]]; then compose start core || warn "请手动恢复 core"; fi
  if [[ $yaml == "$DIR"/.compose.* ]]; then rm -f -- "$yaml"; fi
  if [[ -n $tmp ]]; then rm -f -- "$tmp"; fi
  if [[ $rc != 0 && -n $backup ]]; then
    warn "更新中止，先核对备份 $backup 的完整性。回退前停止服务，保留现状，恢复同一批配置、数据及对应旧镜像；外部数据库另行恢复。"
  fi
}
save() {
  local running
  step "备份配置和本地数据 · 外部 PostgreSQL 请另行备份"
  backup=$(mktemp -d "$DIR/backup-$(date +%Y%m%d-%H%M%S)-XXXXXX")
  cp -- "$yaml" "$envfile" "$backup/"
  docker ps -a --no-trunc --filter label=com.docker.compose.project=dockferry --format '{{.Names}} {{.Image}} {{.ID}}' >"$backup/containers.txt"
  running=$(compose ps -q --status running core)
  if [[ -n $running ]]; then
    docker inspect -f '{{.Image}}' "$running" >"$backup/core-image-id"
    resume=1
    compose stop core
  fi
  tar -C "$DIR" -czf "$backup/data.tar.gz" data
  if [[ -n $resume ]]; then compose start core; resume=; fi
  ok "备份完成  $backup"
}
deploy() {
  local prefix guess p i origin current u
  step "检查环境及部署归属"
  preflight
  check_project
  has curl || die "请安装 curl"
  trap cleanup EXIT
  if [[ -e $yaml || $cmd != install ]]; then
    existing
    current=$(compose config --images)
    printf '当前配置  %s\n' "$current"
    cmd=update
  else
    [[ ! -e $envfile && ! -e $DIR/data ]] || die "检测到已有配置或数据，请先检查目录"
  fi
  case $PORT in 18090|19090|1053|1054|17890|17893) die "与内部端口冲突" ;; esac
  if has ss; then
    if [[ $cmd == install ]]; then
      for p in "$PORT" 18090 19090 1053 1054 17890 17893; do
        if listens "$p"; then die "端口 $p 已占用"; fi
      done
    elif [[ $PORT != "$oldport" ]] && listens "$PORT"; then die "新端口已占用"; fi
  else warn "未安装 ss，无法预查端口"; fi
  grep -qw nft_tproxy /proc/modules 2>/dev/null || modprobe nft_tproxy 2>/dev/null || warn "请确认内核支持 nft_tproxy"
  step "选择镜像与访问地址"
  prefix=$(get DOCKFERRY_IMAGE_PREFIX)
  if [[ -n $REGISTRY || -z $prefix ]]; then
    case ${REGISTRY:-auto} in
      ghcr) prefix=ghcr.io/lansonsam ;;
      dockerhub) prefix=docker.io/lansonsam ;;
      auto)
        if curl -sS -m 5 -o /dev/null https://ghcr.io/v2/ 2>/dev/null; then prefix=ghcr.io/lansonsam
        else prefix=docker.io/lansonsam; warn "GHCR 不可达，切到 Docker Hub"; fi ;;
    esac
  fi
  VERSION=${VERSION:-$(get DOCKFERRY_VERSION)}
  VERSION=${VERSION:-latest}
  [[ $prefix == ghcr.io/lansonsam || $prefix == docker.io/lansonsam ]] || die "镜像源不受支持"
  [[ $VERSION =~ ^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$ ]] || die "请检查原标签"
  printf '目标  %s/dockferry-{core,web}:%s\n' "$prefix" "$VERSION"
  origin=$(get DOCKFERRY_WEB_ORIGIN)
  if [[ -z $origin || -n $HOST ]]; then
    if [[ -z $HOST ]]; then
      guess=$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<NF;i++) if($i=="src") print $(i+1)}' || :)
      if [[ -z $yes && -t 1 ]] && ( : </dev/tty ) 2>/dev/null; then
        read -rp "内网 IPv4 [$guess] › " HOST </dev/tty || die "请指定 --host"
      fi
      HOST=${HOST:-$guess}
      [[ -n $HOST ]] || die "请指定 --host 内网地址"
    fi
    origins
  elif [[ $PORT != "$oldport" ]]; then
    die "修改端口请同时提供 --host，以重新生成允许的来源"
  fi
  if [[ $cmd == update ]]; then
    if [[ $PORT != "$oldport" ]] && ! grep -Fq '${DOCKFERRY_PORT:-3088}' "$yaml"; then
      die "旧模板请先在 web.environment 中增加 PORT: \"\${DOCKFERRY_PORT:-3088}\""
    fi
    save
  else
    mkdir -p -- "$DIR"
    yaml=$(mktemp "$DIR/.compose.XXXXXX")
    write_compose
  fi
  step "校验 Compose 并拉取镜像"
  tmp=$(mktemp "$DIR/.env.XXXXXX")
  if [[ -f $envfile ]]; then cat "$envfile" >"$tmp"; printf '\n' >>"$tmp"; fi
  put DOCKFERRY_DATA "$DIR/data"
  put DOCKFERRY_VERSION "$VERSION"
  put DOCKFERRY_IMAGE_PREFIX "$prefix"
  put DOCKFERRY_PORT "$PORT"
  if [[ -n $HOST ]]; then put DOCKFERRY_WEB_ORIGIN "$origin"; fi
  envfile=$tmp
  compose config -q
  compose pull core web || die "拉取失败，请核对标签或切换 --registry dockerhub / ghcr"
  if [[ $cmd == install ]]; then mkdir -- "$DIR/data"; mv -- "$yaml" "$DIR/compose.yaml"; yaml="$DIR/compose.yaml"; fi
  mv -f -- "$tmp" "$DIR/.env"
  envfile="$DIR/.env"
  tmp=
  step "启动并等待 core 与 web 就绪"
  compose up -d --no-build core web
  for ((i=0;i<30;i++)); do
    if ready; then
      ok "DockFerry 就绪 · ${SECONDS}s"
      printf '%s+-- DockFerry --------------------------------+%s\n  目录  %s\n' "$cyan" "$reset" "$DIR"
      IFS=, read -ra urls <<<"$origin"
      for u in "${urls[@]}"; do
        if [[ $u =~ ^https?://[a-zA-Z0-9.:-]+$ ]]; then printf '  访问  %s\n' "$u"; fi
      done
      printf '  管理  保留 install.sh，运行 sudo bash install.sh doctor --dir %q\n  命令  update · status · uninstall\n' "$DIR"
      printf '首次访问请完成管理员向导。HTTP 仅限可信内网，请勿暴露到公网。\n'
      return
    fi
    sleep 1
  done
  die "未就绪，请用 status 检查容器和日志"
}
uninstall() {
  local answer image netid= links= networks
  if [[ -z $yes && ( ! -t 0 || ! -t 1 ) ]]; then die "非交互卸载必须指定 --yes"; fi
  preflight
  check_project
  existing
  networks=$(docker network ls --format '{{.Name}}')
  if grep -qx dockferry-net <<<"$networks"; then
    managed || die "同名网络缺少受管标签，停止卸载"
    netid=$(network '{{.Id}}')
    links=$(network '{{len .Containers}}')
    [[ $links == 0 ]] || die "仍有 $links 个网络接入，请先在面板关闭代理并恢复业务 DNS，再卸载"
  fi
  image=$(compose config --images | grep '/dockferry-core:')
  warn "即将移除 $DIR 的 core、web 和空闲受管网络"
  if [[ -z $yes ]]; then
    read -rp '继续卸载？[y/N] ' answer
    [[ $answer == [yY] ]] || exit 0
    if [[ -z $purge ]]; then
      read -rp "同时清除 $DIR/data？[y/N] " answer
      if [[ $answer == [yY] ]]; then purge=1; fi
    fi
    read -rp '最终确认，请输入 dockferry › ' answer
    [[ $answer == dockferry ]] || exit 0
  fi
  if [[ -n $purge ]]; then
    [[ $(realpath -- "$DIR/data") == "$DIR/data" && -n $(compose ps -aq core) ]] || die "无法验证受管数据，不执行清理"
    local mounts
    mounts=$(findmnt -rn -o TARGET) || die "无法检查挂载点，已停止清理"
    if awk -v d="$DIR/data" '$0==d || index($0,d"/")==1 {found=1} END{exit !found}' <<<"$mounts"; then die "数据目录包含挂载点"; fi
    warn "将删除 $DIR/data，保留配置、备份和外部数据库"
  fi
  step "移除受管服务"
  compose rm -s -f web core
  if [[ -n $netid ]]; then docker network rm "$netid"; fi
  # 固定脚本不接受宿主机输入，只处理本项目的表、标记和本地路由。
  docker run --pull never --rm --network host --cap-add NET_ADMIN --entrypoint sh "$image" -ec '
    tables=$(nft list tables)
    if echo "$tables" | grep -qx "table inet dockferry"; then nft delete table inet dockferry; fi
    rules=$(ip -4 rule show priority 5100)
    if echo "$rules" | grep -Eq "fwmark 0x1d0( iif df0)? lookup 233( |$)"; then
      ip -4 rule del priority 5100 fwmark 0x1d0 lookup 233
    fi
    if ip -4 route show table 233 2>/dev/null | grep -Eq "^local (default|0.0.0.0/0) dev lo "; then
      ip -4 route del local default dev lo table 233
    fi' || die "网络规则清理失败，请核查 inet dockferry、优先级 5100 和表 233；数据已保留"
  if [[ -n $purge ]]; then
    rm -rf --one-file-system -- "$DIR/data"
    ok "已清除本地数据，配置与备份保留在 $DIR"
  else ok "已卸载，配置与数据保留在 $DIR"; fi
}
case $cmd in
  doctor|diagnose) doctor ;;
  status) status ;;
  remove|uninstall) uninstall ;;
  install|update|upgrade) banner; deploy ;;
esac
