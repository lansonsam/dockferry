"use client";

import {
  Flame,
  Ghost,
  Globe,
  KeyRound,
  Lock,
  Network,
  Radio,
  Shield,
  Sparkles,
  Zap,
  type LucideIcon,
} from "lucide-react";
import { Badge } from "@/components/ui/badge";
import { PROTOCOL_LABEL, type Protocol } from "@/schemas/node";
import { cn } from "@/lib/utils";

type ProtoMeta = { icon: LucideIcon; cls: string };

const PROTO_META: Record<Protocol, ProtoMeta> = {
  vless: { icon: Sparkles, cls: "text-sky-600 dark:text-sky-400" },
  vmess: { icon: Radio, cls: "text-indigo-600 dark:text-indigo-400" },
  trojan: { icon: Shield, cls: "text-amber-600 dark:text-amber-400" },
  shadowsocks: { icon: Ghost, cls: "text-emerald-600 dark:text-emerald-400" },
  hysteria2: { icon: Zap, cls: "text-violet-600 dark:text-violet-400" },
  tuic: { icon: Flame, cls: "text-orange-600 dark:text-orange-400" },
  anytls: { icon: Lock, cls: "text-cyan-600 dark:text-cyan-400" },
  wireguard: { icon: KeyRound, cls: "text-rose-600 dark:text-rose-400" },
  socks: { icon: Network, cls: "text-slate-600 dark:text-slate-400" },
  http: { icon: Globe, cls: "text-zinc-600 dark:text-zinc-400" },
};

export function ProtocolIcon({ protocol, className }: { protocol: Protocol; className?: string }) {
  const { icon: Icon, cls } = PROTO_META[protocol];
  return <Icon className={cn("size-3.5 shrink-0", cls, className)} />;
}

/** 代理协议图标徽章 */
export function ProtocolBadge({ protocol, className }: { protocol: Protocol; className?: string }) {
  return (
    <Badge variant="secondary" className={cn("gap-1 px-2 py-0.5 font-normal", className)}>
      <ProtocolIcon protocol={protocol} className="size-3" />
      <span>{PROTOCOL_LABEL[protocol]}</span>
    </Badge>
  );
}
