# dockferry-core：控制面 + sing-box 子进程，host 网络运行（需要直接改宿主机 nftables / 策略路由）。
# 构建上下文是 deploy.sh 准备的暂存目录：dockferry-core、sing-box 两个 linux/amd64 二进制。
FROM alpine:3
ARG HTTP_PROXY
ARG HTTPS_PROXY
RUN apk add --no-cache nftables iproute2 ca-certificates tzdata
COPY --chmod=0755 dockferry-core sing-box /usr/local/bin/
ENV DOCKFERRY_ADDR=127.0.0.1:18090 \
    DOCKFERRY_DATA_DIR=/data \
    DOCKFERRY_SINGBOX=/usr/local/bin/sing-box \
    DOCKFERRY_CLASH_API=127.0.0.1:19090 \
    DOCKFERRY_WEB_ORIGIN=http://localhost:3088 \
    DOCKFERRY_TRUSTED_PROXIES=127.0.0.1/32 \
    TZ=Asia/Shanghai
VOLUME /data
WORKDIR /data
ENTRYPOINT ["/usr/local/bin/dockferry-core"]
