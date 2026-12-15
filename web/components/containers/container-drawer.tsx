"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Globe, Loader2, LogOut, RotateCw } from "lucide-react";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { StatusBadge } from "@/components/common/status-badge";
import { TrafficChart } from "@/components/common/traffic-chart";
import { ByteText, Mono, SpeedText } from "@/components/common/format";
import { OutboundTag } from "@/components/common/outbound-select";
import { DnsEmpty } from "@/components/dns/dns-empty";
import { containersApi, networkApi } from "@/lib/api/containers";
import { qk } from "@/lib/query-keys";
import { formatClock, formatDateTime, formatBytes } from "@/lib/utils";
import { useContainerProxy } from "./container-proxy-toggle";
import { DnsInjectDialog } from "./dns-inject-dialog";

const DNS_STATUS: Record<string, string> = { ok: "正常", cached: "缓存", blocked: "拦截", fakeip: "FakeIP", error: "错误" };

function Row({ k, children }: { k: string; children: React.ReactNode }) {
  return (
    <div className="flex gap-3 py-1.5 text-sm">
      <span className="w-20 shrink-0 text-muted-foreground">{k}</span>
      <span className="min-w-0 flex-1 break-all">{children}</span>
    </div>
  );
}

/** 容器详情抽屉 */
export function ContainerDrawer({
  id,
  onOpenChange,
  onIdChange,
}: {
  id: string | null;
  onOpenChange: (open: boolean) => void;
  onIdChange?: (newId: string) => void;
}) {
  const { data: c, isPending } = useQuery({
    queryKey: qk.containers.detail(id ?? ""),
    queryFn: () => containersApi.get(id!),
    enabled: !!id,
    refetchInterval: 3000,
  });
  const { data: net } = useQuery({ queryKey: qk.network.get(), queryFn: networkApi.get, enabled: !!id });
  const [injectOpen, setInjectOpen] = useState(false);
  const { mutation, restart } = useContainerProxy();
  const total = c?.traffic24h.reduce((s, p) => s + p.up + p.down, 0) ?? 0;

  return (
    <Sheet open={!!id} onOpenChange={onOpenChange}>
      <SheetContent className="w-full gap-0 overflow-y-auto sm:max-w-xl">
        <SheetHeader className="border-b">
          <SheetTitle className="flex items-center gap-2">
            {c?.name ?? "容器详情"}
            {c && <StatusBadge status={c.state} />}
          </SheetTitle>
          <SheetDescription className="font-mono text-xs">{c?.image ?? "加载中…"}</SheetDescription>
        </SheetHeader>
        {isPending || !c ? (
          <div className="space-y-3 p-4">
            <Skeleton className="h-24" />
            <Skeleton className="h-40" />
          </div>
        ) : (
          <div className="space-y-4 p-4">
            <div className="flex flex-wrap gap-2">
              <Button size="sm" variant="outline" onClick={() => restart.mutate(c)} disabled={restart.isPending}>
                {restart.isPending ? <Loader2 className="animate-spin" /> : <RotateCw />} 重启容器
              </Button>
              {c.proxied ? (
                <Button size="sm" variant="destructive" onClick={() => mutation.mutate({ c, enabled: false, outbound: c.outbound })} disabled={mutation.isPending}>
                  <LogOut /> 移出代理网络
                </Button>
              ) : (
                <Button size="sm" onClick={() => mutation.mutate({ c, enabled: true, outbound: "rule" })} disabled={mutation.isPending || c.state !== "running"}>
                  加入代理网络
                </Button>
              )}
              <div className="ml-auto flex items-center gap-3 text-xs">
                <SpeedText bps={c.upSpeed} direction="up" />
                <SpeedText bps={c.downSpeed} direction="down" />
              </div>
            </div>
            <div className="rounded-lg border px-3 py-1">
              <Row k="容器 ID"><Mono>{c.id.slice(0, 12)}</Mono></Row>
              <Row k="状态">{c.status}</Row>
              <Row k="Compose">{c.composeProject ?? "—"}</Row>
              <Row k="出站">{c.proxied ? <OutboundTag value={c.outbound} /> : <span className="text-muted-foreground">未加入 dockferry-net（直连）</span>}</Row>
              <Row k="网络">
                <div className="space-y-0.5">
                  {c.networks.length === 0 && "—"}
                  {c.networks.map((n) => (
                    <div key={n.name} className="flex items-center gap-2">
                      <Badge variant={n.proxy ? "default" : "secondary"} className="text-xs">{n.name}</Badge>
                      <Mono>{n.ip}</Mono>
                      {n.proxy && <span className="text-xs text-muted-foreground">默认路由（gw-priority 100）</span>}
                    </div>
                  ))}
                </div>
              </Row>
              <Row k="端口">{c.ports.length ? <Mono>{c.ports.join("  ")}</Mono> : "—"}</Row>
              <Row k="创建于">{formatDateTime(c.createdAt)}</Row>
            </div>
            <div>
              <div className="mb-2 flex items-center justify-between text-sm">
                <span className="font-medium">24 小时流量</span>
                <span className="text-xs text-muted-foreground">合计 {formatBytes(total)}</span>
              </div>
              <div className="rounded-lg border p-2">
                <TrafficChart data={c.traffic24h} unit="bytes" height={160} />
              </div>
            </div>
            <Tabs defaultValue="conns">
              <TabsList>
                <TabsTrigger value="conns">实时连接（{c.connections.length}）</TabsTrigger>
                <TabsTrigger value="dns">最近 DNS（{c.recentDns.length}）</TabsTrigger>
                <TabsTrigger value="meta">标签 / 环境</TabsTrigger>
              </TabsList>
              <TabsContent value="conns" className="mt-2 space-y-1">
                {c.connections.length === 0 && <p className="py-4 text-center text-xs text-muted-foreground">没有活跃连接</p>}
                {c.connections.map((x) => (
                  <div key={x.id} className="rounded-md border px-2.5 py-1.5 text-xs">
                    <div className="flex items-center gap-2">
                      <Mono className="min-w-0 flex-1 truncate">{x.host}</Mono>
                      <span className="text-muted-foreground">↑<ByteText bytes={x.up} /> ↓<ByteText bytes={x.down} /></span>
                    </div>
                    <div className="mt-0.5 truncate text-muted-foreground">{x.rule} · {x.chain}</div>
                  </div>
                ))}
              </TabsContent>
              <TabsContent value="dns" className="mt-2 space-y-2">
                <div className="flex items-center justify-between gap-2">
                  <div className="min-w-0 flex-1">
                    <Row k="Docker DNS">
                      {c.configuredDns === undefined ? "未知（后端未提供）" : c.configuredDns.length
                        ? <Mono>{c.configuredDns.join("、")}</Mono>
                        : "沿用 Docker 默认设置"}
                    </Row>
                  </div>
                  <Button size="xs" variant="outline" onClick={() => setInjectOpen(true)}>
                    <Globe className="size-3.5 text-sky-500" />
                    {c.composeProject ? "DNS 注入指引" : "注入 DNS"}
                  </Button>
                </div>
                {c.recentDns.length === 0 ? (
                  <DnsEmpty container={c} />
                ) : (
                  <div className="divide-y rounded-md border text-xs">
                    {c.recentDns.map((d, i) => (
                      <div key={i} className="flex items-center gap-2 px-2.5 py-1.5">
                        <Mono className="text-muted-foreground">{formatClock(d.time)}</Mono>
                        <Mono className="min-w-0 flex-1 truncate">{d.domain}</Mono>
                        <span className="text-muted-foreground">{d.qtype}</span>
                        <Badge variant={d.status === "blocked" ? "destructive" : "secondary"} className="text-xs">{DNS_STATUS[d.status] ?? d.status}</Badge>
                      </div>
                    ))}
                  </div>
                )}
              </TabsContent>
              <TabsContent value="meta" className="mt-2 space-y-1 font-mono text-xs">
                {Object.entries(c.labels).map(([k, v]) => (
                  <div key={k} className="truncate"><span className="text-muted-foreground">{k}=</span>{v}</div>
                ))}
                {c.env.map((e) => <div key={e} className="truncate text-muted-foreground">{e}</div>)}
              </TabsContent>
            </Tabs>
          </div>
        )}
      </SheetContent>
      <DnsInjectDialog
        container={c ?? null}
        gateway={net?.gateway}
        networkName={net?.name}
        open={injectOpen}
        onOpenChange={setInjectOpen}
        onJoinProxy={(target) => mutation.mutate({ c: target, enabled: true, outbound: target.outbound })}
        onSuccess={(newId) => onIdChange?.(newId)}
      />
    </Sheet>
  );
}
