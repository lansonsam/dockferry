import type { NextConfig } from "next";

const coreUrl = process.env.GATEWAY_CORE_URL?.replace(/\/+$/, "");

const nextConfig: NextConfig = {
  // 开发时允许局域网 / VPN 用 IP 访问；Next 16 默认拦截跨域的 /_next 开发资源和 HMR，页面会无法交互。只影响 next dev。
  allowedDevOrigins: ["192.168.50.*", "10.8.0.*"],
  output: "standalone",
  turbopack: {
    rules: {
      "*.css": {
        loaders: ["@tailwindcss/turbopack"],
        as: "*.css",
      },
    },
  },
  async rewrites() {
    // 仅在设置了 GATEWAY_CORE_URL 时把 /api/v1/* 与 /ws/* 反向代理到 dockferry-core
    if (process.env.NEXT_PUBLIC_USE_MOCK === "1" || !coreUrl) return [];
    return {
      beforeFiles: [
        { source: "/api/v1/:path*", destination: `${coreUrl}/api/v1/:path*` },
        { source: "/ws/:path*", destination: `${coreUrl}/ws/:path*` },
      ],
      afterFiles: [],
      fallback: [],
    };
  },
};

export default nextConfig;
