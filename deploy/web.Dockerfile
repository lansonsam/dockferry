# dockferry-web：Next standalone 产物。GATEWAY_CORE_URL 两处都要：构建时写进 rewrites（/api/v1、/ws 转发），
# 运行时给 proxy.ts 校验会话 / 初始化状态（没有它，失效的 Cookie 会在 /login 和 / 之间来回跳）。
FROM alpine:3
ARG HTTP_PROXY
ARG HTTPS_PROXY
RUN apk add --no-cache nodejs tzdata
WORKDIR /app
COPY web/ /app/
ENV NODE_ENV=production HOSTNAME=127.0.0.1 PORT=3088 TZ=Asia/Shanghai \
    GATEWAY_CORE_URL=http://127.0.0.1:18090
USER nobody
ENTRYPOINT ["node", "server.js"]
