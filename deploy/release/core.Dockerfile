# 正式版 core 镜像（CI 构建，上下文是仓库根目录）：
#   build  阶段编译 dockferry-core；
#   singbox 阶段下载官方 musl 版 sing-box 并校验 SHA256（alpine 没有 glibc，普通版跑不起来）；
#   运行阶段只带 nftables / iproute2。
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_TIME=
RUN PKG=dockferry.local/core/internal/buildinfo && \
    CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X ${PKG}.Version=${VERSION} -X ${PKG}.Commit=${COMMIT} -X ${PKG}.BuildTime=${BUILD_TIME}" \
      -o /out/dockferry-core .

FROM alpine:3 AS singbox
ARG SINGBOX_VERSION=1.14.8
ARG SINGBOX_SHA256=b7d7d02a8a91e0173988acf345454e982feedb9d97a17e92eca787f17207dbee
RUN apk add --no-cache curl && \
    curl -fsSL -o /tmp/sb.tar.gz \
      "https://github.com/SagerNet/sing-box/releases/download/v${SINGBOX_VERSION}/sing-box-${SINGBOX_VERSION}-linux-amd64-musl.tar.gz" && \
    echo "${SINGBOX_SHA256}  /tmp/sb.tar.gz" | sha256sum -c - && \
    tar -xzf /tmp/sb.tar.gz -C /tmp && \
    install -m 0755 "/tmp/sing-box-${SINGBOX_VERSION}-linux-amd64-musl/sing-box" /out-sing-box

FROM alpine:3
RUN apk add --no-cache nftables iproute2 ca-certificates tzdata
COPY --from=build /out/dockferry-core /usr/local/bin/dockferry-core
COPY --from=singbox /out-sing-box /usr/local/bin/sing-box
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
