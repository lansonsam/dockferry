import { ApiError } from "@/lib/api/client";
import { PROXY_LABEL } from "@/lib/brand";
import type { EnvCheck, SetupComplete, SetupNetwork, SetupResult } from "@/schemas/setup";
import type { Network } from "@/schemas/container";
import { buildConfigJson, db, mutateBoth } from "./db";
import { sleep, uid } from "./random";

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

export async function setupComplete(input: SetupComplete): Promise<SetupResult> {
  await sleep(1400);
  // 完整向导在「密码」步骤只提交密码（和可选的数据库），其余配置之后走普通接口。
  if (!input.network) {
    await serverFetch("/api/mock/setup/complete", { method: "POST", body: JSON.stringify({ password: input.password }) });
    return { ok: true, nodesAdded: 0, containersJoined: 0, snapshotId: null };
  }
  const d = db();
  // 1. 网络（若上一步没点“创建”，这里补建）
  if (d.network.name !== input.network.name || d.network.status !== "ok") await setupNetwork(input.network);

  // 2. 订阅 / 节点：向导里的改动直接应用（不走草稿）
  let nodesAdded = 0;
  if (input.subscription?.url) {
    const sub = input.subscription;
    mutateBoth((s) => {
      if (!s.subscriptions.some((x) => x.url === sub.url))
        s.subscriptions.push({
          id: uid("sub-"), name: sub.name || "我的订阅", url: sub.url, enabled: true, autoUpdateHours: 12, include: "", exclude: "", renameRules: "",
          nodeCount: 0, lastUpdated: null, usage: null, history: [],
        });
    });
  }
  if (input.nodeLinks?.trim()) {
    const { handleMock } = await import("./handlers");
    const r = (await handleMock("POST", "/nodes/import", { text: input.nodeLinks })) as { added: number };
    nodesAdded = r.added;
  }

  // 3. DNS 预设
  mutateBoth((s) => {
    const domestic = input.dns.preset === "domestic_first";
    s.dnsConfig.fakeip.enabled = input.dns.fakeip;
    s.dnsConfig.finalServer = domestic ? "阿里 DoH" : "Cloudflare DoH";
    s.dnsConfig.antiPollution = domestic ? "verify_cn_ip" : "foreign_first";
    for (const f of s.dnsFilters) if (f.id === "flt-1" || f.id === "flt-3") f.enabled = input.dns.adblock;
    if (!input.dns.adblock) for (const f of s.dnsFilters) f.enabled = false;
  });

  // 4. 容器加入代理网络
  let containersJoined = 0;
  const used = new Set(d.containers.flatMap((c) => c.networks.filter((n) => n.proxy).map((n) => n.ip)));
  for (const id of input.containers) {
    const c = d.containers.find((x) => x.id === id);
    if (!c || c.proxied || c.state !== "running" || c.networks.some((n) => n.name === "host")) continue;
    let i = 30;
    while (used.has(`172.30.0.${i}`)) i++;
    used.add(`172.30.0.${i}`);
    c.networks.unshift({ name: d.network.name, ip: `172.30.0.${i}`, proxy: true });
    c.proxied = true;
    c.outbound = "rule";
    c.labels[PROXY_LABEL] = "true";
    containersJoined++;
  }
  d.network.members = d.containers.filter((c) => c.proxied).length;

  // 5. 快照 + 草稿同步
  const snapId = uid("snap-");
  d.snapshots.unshift({
    meta: { id: snapId, createdAt: new Date().toISOString(), reason: "初始化向导", sizeBytes: buildConfigJson(d.applied).length, changes: 0, auto: true },
    state: structuredClone(d.applied),
  });
  d.draft = structuredClone(d.applied);
  d.changes = [];

  // 6. 服务端：标记已初始化、保存密码、签发会话
  await serverFetch("/api/mock/setup/complete", { method: "POST", body: JSON.stringify({ password: input.password }) });
  return { ok: true, nodesAdded, containersJoined, snapshotId: snapId };
}
