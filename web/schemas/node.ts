import { z } from "zod";
import { idSchema } from "./common";

export const PROTOCOLS = [
  "vmess",
  "vless",
  "trojan",
  "shadowsocks",
  "hysteria2",
  "tuic",
  "anytls",
  "wireguard",
  "socks",
  "http",
] as const;
export const protocolSchema = z.enum(PROTOCOLS);
export type Protocol = z.infer<typeof protocolSchema>;

export const PROTOCOL_LABEL: Record<Protocol, string> = {
  vmess: "VMess",
  vless: "VLESS",
  trojan: "Trojan",
  shadowsocks: "Shadowsocks",
  hysteria2: "Hysteria2",
  tuic: "TUIC",
  anytls: "AnyTLS",
  wireguard: "WireGuard",
  socks: "SOCKS5",
  http: "HTTP",
};

export const transportSchema = z.enum(["tcp", "ws", "grpc", "http"]);
const nodeUuid = z.union([z.uuid("UUID 格式不正确"), z.literal("")], { error: "UUID 格式不正确" });

const common = {
  name: z.string().min(1, "请输入节点名称").max(64),
  server: z.string().min(1, "请输入服务器地址"),
  port: z
    .number({ error: "请输入端口" })
    .int()
    .min(1, "端口范围 1-65535")
    .max(65535, "端口范围 1-65535"),
  region: z.string().max(4),
};

const vmess = z.object({
  protocol: z.literal("vmess"),
  ...common,
  uuid: nodeUuid,
  alterId: z.number().int().min(0),
  security: z.enum(["auto", "aes-128-gcm", "chacha20-poly1305", "none"]),
  transport: transportSchema,
  path: z.string(),
  tls: z.boolean(),
  sni: z.string(),
});
const vless = z.object({
  protocol: z.literal("vless"),
  ...common,
  uuid: nodeUuid,
  flow: z.enum(["", "xtls-rprx-vision"]),
  transport: transportSchema,
  tls: z.boolean(),
  sni: z.string(),
  reality: z.boolean(),
  publicKey: z.string(),
  shortId: z.string(),
  fingerprint: z.enum(["chrome", "firefox", "safari", "edge", "random"]),
});
const trojan = z.object({
  protocol: z.literal("trojan"),
  ...common,
  password: z.string(),
  sni: z.string(),
  transport: transportSchema,
  insecure: z.boolean(),
});
const shadowsocks = z.object({
  protocol: z.literal("shadowsocks"),
  ...common,
  method: z.enum([
    "2022-blake3-aes-128-gcm",
    "2022-blake3-aes-256-gcm",
    "aes-128-gcm",
    "aes-256-gcm",
    "chacha20-ietf-poly1305",
  ]),
  password: z.string(),
  plugin: z.string(),
});
const hysteria2 = z.object({
  protocol: z.literal("hysteria2"),
  ...common,
  password: z.string(),
  sni: z.string(),
  upMbps: z.number().int().min(0),
  downMbps: z.number().int().min(0),
  obfsPassword: z.string(),
  insecure: z.boolean(),
});
const tuic = z.object({
  protocol: z.literal("tuic"),
  ...common,
  uuid: nodeUuid,
  password: z.string(),
  congestion: z.enum(["bbr", "cubic", "new_reno"]),
  sni: z.string(),
  alpn: z.string(),
});
const anytls = z.object({
  protocol: z.literal("anytls"),
  ...common,
  password: z.string(),
  sni: z.string(),
  /** 逗号分隔，如 "h2,http/1.1"；空串 = 不协商 ALPN */
  alpn: z.string(),
  fingerprint: z.enum(["", "chrome", "firefox", "safari", "edge", "random"]),
  insecure: z.boolean(),
});
const wireguard = z.object({
  protocol: z.literal("wireguard"),
  ...common,
  privateKey: z.string(),
  peerPublicKey: z.string().min(1, "请输入对端公钥"),
  preSharedKey: z.string(),
  localAddress: z.string().min(1, "请输入本地地址"),
  mtu: z.number().int().min(576).max(9000),
});
const socks = z.object({
  protocol: z.literal("socks"),
  ...common,
  username: z.string(),
  password: z.string(),
});
const http = z.object({
  protocol: z.literal("http"),
  ...common,
  username: z.string(),
  password: z.string(),
  tls: z.boolean(),
});

/** 表单与 API 共用的节点输入（Zod discriminated union） */
export const nodeInputSchema = z.discriminatedUnion("protocol", [
  vmess,
  vless,
  trojan,
  shadowsocks,
  hysteria2,
  tuic,
  anytls,
  wireguard,
  socks,
  http,
]);
export type NodeInput = z.infer<typeof nodeInputSchema>;

const requiredNodeSecrets = {
  vmess: ["uuid"],
  vless: ["uuid"],
  trojan: ["password"],
  shadowsocks: ["password"],
  hysteria2: ["password"],
  tuic: ["uuid", "password"],
  anytls: ["password"],
  wireguard: ["privateKey"],
  socks: [],
  http: [],
} as const satisfies Record<Protocol, readonly string[]>;

export const optionalNodeSecret = {
  hysteria2: "obfsPassword",
  wireguard: "preSharedKey",
  socks: "password",
  http: "password",
} as const satisfies Partial<Record<Protocol, string>>;
export type OptionalNodeSecret = (typeof optionalNodeSecret)[keyof typeof optionalNodeSecret];

export function optionalNodeSecretFor(protocol: Protocol): OptionalNodeSecret | undefined {
  return Object.hasOwn(optionalNodeSecret, protocol)
    ? optionalNodeSecret[protocol as keyof typeof optionalNodeSecret]
    : undefined;
}

export function nodeSecretKeys(protocol: Protocol): readonly string[] {
  const optional = optionalNodeSecretFor(protocol);
  return optional ? [...requiredNodeSecrets[protocol], optional] : requiredNodeSecrets[protocol];
}

/** 创建或切换协议时，必填凭据必须随请求提交。 */
export const nodeWriteSchema = nodeInputSchema.superRefine((node, ctx) => {
  const fields: Partial<Record<"uuid" | "password" | "privateKey", string>> = node;
  const messages = { uuid: "请输入 UUID", password: "请输入密码", privateKey: "请输入私钥" };
  for (const key of requiredNodeSecrets[node.protocol]) {
    if (!fields[key]) ctx.addIssue({ code: "custom", path: [key], message: messages[key] });
  }
});

const nodeMeta = z.object({
  id: idSchema,
  enabled: z.boolean(),
  subscriptionId: z.string().nullable(),
  /** ms；null = 未测；-1 = 超时 */
  latency: z.number().nullable(),
  testedAt: z.string().nullable(),
});

export const nodeSchema = z.intersection(nodeInputSchema, nodeMeta);
export type Node = z.infer<typeof nodeSchema>;
export const nodeListSchema = z.array(nodeSchema);
export type NodePatch = {
  [P in Protocol]: Partial<Omit<Extract<NodeInput, { protocol: P }>, OptionalNodeSecret>>;
}[Protocol] &
  Partial<Record<OptionalNodeSecret, string | null>> &
  { enabled?: boolean };

export const nodeImportResultSchema = z.object({
  added: z.number(),
  skipped: z.number(),
  errors: z.array(z.string()),
});
export type NodeImportResult = z.infer<typeof nodeImportResultSchema>;

export const delayResultSchema = z.array(
  z.object({ id: idSchema, skipped: z.boolean().default(false), latency: z.number().nullable() }),
);

/** 常用地区简称（置顶与简洁显示；其余全部 ISO 国家/地区自动由 Intl.DisplayNames 提供中文名） */
export const REGIONS: Record<string, { name: string }> = {
  HK: { name: "香港" },
  JP: { name: "日本" },
  SG: { name: "新加坡" },
  TW: { name: "台湾" },
  US: { name: "美国" },
  KR: { name: "韩国" },
  DE: { name: "德国" },
  GB: { name: "英国" },
  FR: { name: "法国" },
  NL: { name: "荷兰" },
  CA: { name: "加拿大" },
  AU: { name: "澳大利亚" },
  RU: { name: "俄罗斯" },
  TR: { name: "土耳其" },
  IN: { name: "印度" },
  MO: { name: "澳门" },
  CN: { name: "中国" },
  AE: { name: "阿联酋" },
};

let zhRegionNames: Intl.DisplayNames | null | undefined;
let enRegionNames: Intl.DisplayNames | null | undefined;

function getRegionDisplay(lang: "zh-CN" | "en"): Intl.DisplayNames | null {
  if (lang === "zh-CN") {
    if (zhRegionNames === undefined) {
      try {
        zhRegionNames = new Intl.DisplayNames(["zh-CN"], { type: "region" });
      } catch {
        zhRegionNames = null;
      }
    }
    return zhRegionNames;
  }
  if (enRegionNames === undefined) {
    try {
      enRegionNames = new Intl.DisplayNames(["en"], { type: "region" });
    } catch {
      enRegionNames = null;
    }
  }
  return enRegionNames;
}

/** 把地区代码规范化：去空白、转大写、UK → GB。统计、筛选、显示共用同一套规则。 */
export function normalizeRegion(code: string | null | undefined): string {
  const key = (code ?? "").trim().toUpperCase();
  return key === "UK" ? "GB" : key;
}

/** 全球全部 ISO 两位地区代码 → 中文名（含英文搜索别名） */
export function regionOf(code: string): { name: string; en?: string } {
  const key = normalizeRegion(code);
  if (!key) return { name: "未知" };
  if (REGIONS[key]) return { name: REGIONS[key].name, en: getRegionDisplay("en")?.of(key) };
  // 只有标准 2 位 ISO 字母码才调用 Intl.DisplayNames.of（历史值如 USA、香港 等直接回退原文，不抛 RangeError）
  if (/^[A-Z]{2}$/.test(key)) {
    try {
      const en = getRegionDisplay("en")?.of(key);
      const zh = getRegionDisplay("zh-CN")?.of(key);
      if (zh && zh !== key) return { name: zh, en };
      return { name: key, en };
    } catch {
      // 非法代码：回退原文
    }
  }
  return { name: key };
}

/** 各协议的表单字段（NodeForm 按协议动态渲染） */
export type FieldSpec =
  | { name: string; label: string; kind: "text" | "password"; placeholder?: string; mono?: boolean; hint?: string }
  | { name: string; label: string; kind: "number"; placeholder?: string }
  | { name: string; label: string; kind: "switch"; hint?: string }
  | { name: string; label: string; kind: "select"; options: readonly string[] };

/** 凭据字段的编辑提示：接口返回脱敏空串，留空提交表示保留原值 */
export const SECRET_KEEP_HINT = "留空表示保留原值";

export const PROTOCOL_FIELDS: Record<Protocol, FieldSpec[]> = {
  vmess: [
    { name: "uuid", label: "UUID", kind: "password", mono: true, hint: SECRET_KEEP_HINT },
    { name: "alterId", label: "Alter ID", kind: "number" },
    { name: "security", label: "加密方式", kind: "select", options: vmess.shape.security.options },
    { name: "transport", label: "传输协议", kind: "select", options: transportSchema.options },
    { name: "path", label: "路径 / 服务名", kind: "text", placeholder: "/ws", mono: true },
    { name: "tls", label: "TLS", kind: "switch" },
    { name: "sni", label: "SNI", kind: "text", mono: true },
  ],
  vless: [
    { name: "uuid", label: "UUID", kind: "password", mono: true, hint: SECRET_KEEP_HINT },
    { name: "flow", label: "Flow", kind: "select", options: vless.shape.flow.options },
    { name: "transport", label: "传输协议", kind: "select", options: transportSchema.options },
    { name: "tls", label: "TLS", kind: "switch" },
    { name: "sni", label: "SNI", kind: "text", mono: true },
    { name: "reality", label: "REALITY", kind: "switch", hint: "启用后需填写公钥与 Short ID" },
    { name: "publicKey", label: "REALITY 公钥", kind: "text", mono: true },
    { name: "shortId", label: "Short ID", kind: "text", mono: true },
    { name: "fingerprint", label: "uTLS 指纹", kind: "select", options: vless.shape.fingerprint.options },
  ],
  trojan: [
    { name: "password", label: "密码", kind: "password", hint: SECRET_KEEP_HINT },
    { name: "sni", label: "SNI", kind: "text", mono: true },
    { name: "transport", label: "传输协议", kind: "select", options: transportSchema.options },
    { name: "insecure", label: "跳过证书验证", kind: "switch" },
  ],
  shadowsocks: [
    { name: "method", label: "加密方式", kind: "select", options: shadowsocks.shape.method.options },
    { name: "password", label: "密码", kind: "password", hint: SECRET_KEEP_HINT },
    { name: "plugin", label: "插件（可选）", kind: "text", placeholder: "obfs-local;obfs=http", mono: true },
  ],
  hysteria2: [
    { name: "password", label: "密码", kind: "password", hint: SECRET_KEEP_HINT },
    { name: "sni", label: "SNI", kind: "text", mono: true },
    { name: "upMbps", label: "上行带宽 (Mbps)", kind: "number" },
    { name: "downMbps", label: "下行带宽 (Mbps)", kind: "number" },
    { name: "obfsPassword", label: "Salamander 混淆密码", kind: "password", hint: SECRET_KEEP_HINT },
    { name: "insecure", label: "跳过证书验证", kind: "switch" },
  ],
  tuic: [
    { name: "uuid", label: "UUID", kind: "password", mono: true, hint: SECRET_KEEP_HINT },
    { name: "password", label: "密码", kind: "password", hint: SECRET_KEEP_HINT },
    { name: "congestion", label: "拥塞控制", kind: "select", options: tuic.shape.congestion.options },
    { name: "sni", label: "SNI", kind: "text", mono: true },
    { name: "alpn", label: "ALPN", kind: "text", placeholder: "h3", mono: true },
  ],
  anytls: [
    { name: "password", label: "密码", kind: "password", hint: SECRET_KEEP_HINT },
    { name: "sni", label: "SNI", kind: "text", mono: true },
    { name: "alpn", label: "ALPN", kind: "text", placeholder: "h2", mono: true },
    { name: "fingerprint", label: "uTLS 指纹", kind: "select", options: anytls.shape.fingerprint.options },
    { name: "insecure", label: "跳过证书验证", kind: "switch" },
  ],
  wireguard: [
    { name: "privateKey", label: "私钥", kind: "password", hint: SECRET_KEEP_HINT },
    { name: "peerPublicKey", label: "对端公钥", kind: "text", mono: true },
    { name: "preSharedKey", label: "预共享密钥", kind: "password", hint: SECRET_KEEP_HINT },
    { name: "localAddress", label: "本地地址", kind: "text", placeholder: "10.0.0.2/32", mono: true },
    { name: "mtu", label: "MTU", kind: "number" },
  ],
  socks: [
    { name: "username", label: "用户名", kind: "text" },
    { name: "password", label: "密码", kind: "password", hint: SECRET_KEEP_HINT },
  ],
  http: [
    { name: "username", label: "用户名", kind: "text" },
    { name: "password", label: "密码", kind: "password", hint: SECRET_KEEP_HINT },
    { name: "tls", label: "HTTPS", kind: "switch" },
  ],
};

const ZERO_UUID = "00000000-0000-4000-8000-000000000000";

/** 切换协议时的默认值（保留名称/地址/端口/地区） */
export function defaultNodeInput(protocol: Protocol, base?: Partial<NodeInput>): NodeInput {
  const c = {
    name: base?.name ?? "",
    server: base?.server ?? "",
    port: base?.port ?? 443,
    region: base?.region ?? "",
  };
  switch (protocol) {
    case "vmess":
      return { ...c, protocol, uuid: ZERO_UUID, alterId: 0, security: "auto", transport: "ws", path: "/", tls: true, sni: "" };
    case "vless":
      return { ...c, protocol, uuid: ZERO_UUID, flow: "xtls-rprx-vision", transport: "tcp", tls: true, sni: "", reality: true, publicKey: "", shortId: "", fingerprint: "chrome" };
    case "trojan":
      return { ...c, protocol, password: "", sni: "", transport: "tcp", insecure: false };
    case "shadowsocks":
      return { ...c, protocol, method: "2022-blake3-aes-128-gcm", password: "", plugin: "" };
    case "hysteria2":
      return { ...c, protocol, password: "", sni: "", upMbps: 50, downMbps: 200, obfsPassword: "", insecure: false };
    case "tuic":
      return { ...c, protocol, uuid: ZERO_UUID, password: "", congestion: "bbr", sni: "", alpn: "h3" };
    case "anytls":
      return { ...c, protocol, password: "", sni: "", alpn: "", fingerprint: "chrome", insecure: false };
    case "wireguard":
      return { ...c, protocol, privateKey: "", peerPublicKey: "", preSharedKey: "", localAddress: "10.0.0.2/32", mtu: 1408 };
    case "socks":
      return { ...c, protocol, port: base?.port ?? 1080, username: "", password: "" };
    case "http":
      return { ...c, protocol, port: base?.port ?? 8080, username: "", password: "", tls: false };
  }
}
