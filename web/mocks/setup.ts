import { ApiError } from "@/lib/api/client";
import type { EnvCheck, SetupNetwork } from "@/schemas/setup";
import type { Network } from "@/schemas/container";
import { db } from "./db";
import { sleep } from "./random";

/** 浏览器 mock 与 Next 服务端 mock 状态之间的桥（初始化状态需要被 proxy.ts 读到） */
async function serverFetch(path: string, init?: RequestInit) {
  const res = await fetch(path, { ...init, headers: { "Content-Type": "application/json" } });
  const data: unknown = await res.json().catch(() => null);
  if (!res.ok) {
    const err = (data as { error?: { code?: string; message?: string } } | null)?.error;
    throw new ApiError(res.status, err?.code ?? `HTTP_${res.status}`, err?.message ?? res.statusText);
  }
  return data;
}

export const setupClaim = () => serverFetch("/api/mock/setup/claim", { method: "POST" });
export const setupStatus = () => serverFetch("/api/mock/setup/status");

export async function setupCheck(): Promise<EnvCheck[]> {
  await sleep(900);
  const first = db().setupCheckRuns++ === 0;
  return [
    { id: "docker", name: "Docker socket", status: "pass", detail: "/var/run/docker.sock 可读写 · Docker 29.1.0", fix: null },
    { id: "nftables", name: "nftables", status: "pass", detail: "nft v1.1.1，可创建 table inet dockferry", fix: null },
    first
      ? { id: "tproxy", name: "TPROXY 内核模块", status: "warn", detail: "xt_TPROXY / nft_tproxy 尚未加载，初始化时会尝试自动加载", fix: "modprobe nft_tproxy && echo nft_tproxy >> /etc/modules-load.d/dockferry.conf" }
      : { id: "tproxy", name: "TPROXY 内核模块", status: "pass", detail: "nft_tproxy 已加载", fix: null },
    { id: "singbox", name: "sing-box", status: "pass", detail: "版本 1.12.4（最低要求 1.11.0）", fix: null },
    first
      ? { id: "ports", name: "端口占用", status: "fail", detail: "53 端口被 systemd-resolved 占用（DNS 劫持需要监听 1053，并由 nftables 转发 53）", fix: "sudo sed -i 's/#DNSStubListener=yes/DNSStubListener=no/' /etc/systemd/resolved.conf && sudo systemctl restart systemd-resolved" }
      : { id: "ports", name: "端口占用", status: "pass", detail: "17890 / 17893 / 1053 可用", fix: null },
    { id: "tailscale", name: "Tailscale 共存", status: "warn", detail: "检测到 tailscaled，策略路由将使用表 100 / 优先级 9000，避开 5210–5270 与表 52", fix: null },
  ];
}

export async function setupNetwork(input: SetupNetwork): Promise<Network> {
  await sleep(1200);
  const d = db();
  const old = d.network.name;
  Object.assign(d.network, { name: input.name, subnet: input.subnet, gateway: input.gateway, status: "ok", drift: [], checkedAt: new Date().toISOString() });
  d.network.nftables = d.network.nftables.map((r) => ({ ...r, ok: true }));
  for (const c of d.containers) for (const n of c.networks) if (n.proxy || n.name === old) n.name = input.name;
  return d.network;
}

export const setupAdmin = (input: unknown) =>
  serverFetch("/api/mock/setup/admin", { method: "POST", body: JSON.stringify(input) });

export const setupComplete = (input: unknown) =>
  serverFetch("/api/mock/setup/complete", { method: "POST", body: JSON.stringify(input) });
