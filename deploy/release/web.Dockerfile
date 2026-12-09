# 正式版 web 镜像（CI 构建，上下文是仓库根目录）。
# GATEWAY_CORE_URL 构建时写进 rewrites（/api/v1、/ws 转发到 core），运行时给 proxy.ts 校验会话，两处都要。
FROM node:24-alpine AS build
WORKDIR /web
COPY web/package.json web/package-lock.json ./
COPY web/scripts ./scripts
RUN npm ci --no-audit --no-fund
COPY web/ ./
ENV NEXT_PUBLIC_USE_MOCK=0 GATEWAY_CORE_URL=http://127.0.0.1:18090 NEXT_TELEMETRY_DISABLED=1
RUN npm run build && \
    mkdir -p /out && cp -r .next/standalone/. /out/ && \
    mkdir -p /out/.next && cp -r .next/static /out/.next/static && \
    if [ -d public ]; then cp -r public /out/public; fi

FROM node:24-alpine
RUN apk add --no-cache tzdata
WORKDIR /app
COPY --from=build /out/ /app/
ENV NODE_ENV=production HOSTNAME=0.0.0.0 PORT=3088 TZ=Asia/Shanghai NEXT_TELEMETRY_DISABLED=1 \
    GATEWAY_CORE_URL=http://127.0.0.1:18090
USER node
ENTRYPOINT ["node", "server.js"]
