"use client";

import { useMemo, useState } from "react";
import { useSearchParams, useRouter, usePathname } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { Boxes, ChevronRight, List, LogIn, LogOut, Network as NetworkIcon, RotateCw, Search, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Label } from "@/components/ui/label";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { PageHeader } from "@/components/common/page-header";
import { StatusBadge } from "@/components/common/status-badge";
import { Mono, SpeedText } from "@/components/common/format";
import { OutboundSelect } from "@/components/common/outbound-select";
import { EmptyState, ErrorState, ListSkeleton } from "@/components/common/empty-state";
import { useContainers } from "@/hooks/queries";
import { useActionMutation } from "@/hooks/use-api";
import { networkApi } from "@/lib/api/containers";
import { qk } from "@/lib/query-keys";
import { useUiStore } from "@/stores/ui-store";
import type { Container } from "@/schemas/container";
import { cn } from "@/lib/utils";
import { ContainerProxyToggle, useContainerProxy } from "./container-proxy-toggle";
import { ContainerDrawer } from "./container-drawer";
import { DnsInjectDialog } from "./dns-inject-dialog";
import { NetworkPage } from "./network-page";
import { TopologyCanvas } from "./topology-canvas";
import { useColumnToggle } from "@/components/common/column-toggle";

function ipOf(c: Container) {
  return c.networks.find((n) => n.proxy)?.ip ?? c.networks[0]?.ip ?? "—";
}

export function ContainersPage() {
  const params = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  const containers = useContainers();
  const net = useQuery({ queryKey: qk.network.get(), queryFn: networkApi.get });
  const repair = useActionMutation(() => networkApi.repair(), {
    invalidate: [qk.network.get(), qk.containers.all],
    success: "dockferry-net 与 nftables 规则已修复",
  });
  const { mutation, restart } = useContainerProxy();
  const view = useUiStore((s) => s.containerView);
  const setView = useUiStore((s) => s.setContainerView);
  const [q, setQ] = useState("");
  const [onlyProxied, setOnlyProxied] = useState(false);
  const [grouped, setGrouped] = useState(true);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set());
  const [dnsTarget, setDnsTarget] = useState<Container | null>(null);
  const tab = params.get("tab") === "network" ? "network" : "containers";
  const setTab = (next: string) => {
    const sp = new URLSearchParams(params.toString());
    if (next === "network") sp.set("tab", "network");
    else sp.delete("tab");
    const qs = sp.toString();
    router.replace(qs ? `${pathname}?${qs}` : pathname, { scroll: false });
  };
  const openId = params.get("open");
  const cols = useColumnToggle({ ip: "IP", networks: "网络", speed: "实时速率", outbound: "出站" }, ["ip", "outbound"]);
  const setOpenId = (id: string | null) => {
    const sp = new URLSearchParams(params.toString());
    if (id) sp.set("open", id);
    else sp.delete("open");
    const qs = sp.toString();
    router.replace(qs ? `${pathname}?${qs}` : pathname, { scroll: false });
  };

  const list = useMemo(() => {
    const kw = q.trim().toLowerCase();
    return (containers.data ?? []).filter(
      (c) => (!onlyProxied || c.proxied) && (!kw || c.name.includes(kw) || c.image.toLowerCase().includes(kw) || ipOf(c).includes(kw)),
    );
  }, [containers.data, q, onlyProxied]);

  const groups = useMemo(() => {
    if (!grouped) return [{ key: "全部容器", items: list }];
    const m = new Map<string, Container[]>();
    for (const c of list) {
      const k = c.composeProject ?? "（独立容器）";
      m.set(k, [...(m.get(k) ?? []), c]);
    }
    return [...m.entries()].map(([key, items]) => ({ key, items }));
  }, [list, grouped]);

  const all = containers.data ?? [];
  const toggleSel = (id: string) =>
    setSelected((s) => {
      const n = new Set(s);
      if (n.has(id)) n.delete(id);
      else n.add(id);
      return n;
    });
  const sel = all.filter((c) => selected.has(c.id));
  const batch = (enabled: boolean) => {
    for (const c of sel) if (c.proxied !== enabled && c.state === "running") mutation.mutate({ c, enabled, outbound: c.outbound });
    setSelected(new Set());
  };

  return (
    <>
      <PageHeader
        title="容器拓扑"
        description={
          tab === "network"
            ? "dockferry-net、nftables 透明代理与策略路由状态"
            : containers.data
              ? `${all.length} 个容器 · ${all.filter((c) => c.proxied).length} 个走代理`
              : undefined
        }
        actions={
          tab === "containers" ? (
            <ToggleGroup
              type="single"
              variant="outline"
              value={view}
              onValueChange={(v) => v && setView(v as "canvas" | "table")}
              className="hidden md:inline-flex"
            >
              <ToggleGroupItem value="canvas" className="gap-1.5 px-3" aria-label="拓扑画布视图">
                <NetworkIcon className="size-3.5" /> 拓扑画布
              </ToggleGroupItem>
              <ToggleGroupItem value="table" className="gap-1.5 px-3" aria-label="列表表格视图">
                <List className="size-3.5" /> 列表表格
              </ToggleGroupItem>
            </ToggleGroup>
          ) : undefined
        }
      />

      <div className="mb-6">
        <Tabs value={tab} onValueChange={setTab}>
          <TabsList>
            <TabsTrigger value="containers" className="gap-1.5 px-3.5">
              <Boxes className="size-3.5" /> 拓扑与列表
              {containers.data && <span className="font-mono text-xs text-muted-foreground">{all.length}</span>}
            </TabsTrigger>
            <TabsTrigger value="network" className="gap-1.5 px-3.5">
              <NetworkIcon className="size-3.5" /> 代理网络
            </TabsTrigger>
          </TabsList>
        </Tabs>
      </div>

      {tab === "network" ? (
        <NetworkPage embedded />
      ) : (
        <>
      <div className="mb-6 flex flex-wrap items-center gap-5">
        <div className="relative w-full sm:w-72">
          <Search className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input data-page-search value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索容器" className="pl-9" />
        </div>
        <div className="flex items-center gap-2">
          <Switch id="only-proxied" checked={onlyProxied} onCheckedChange={setOnlyProxied} />
          <Label htmlFor="only-proxied">只看走代理</Label>
        </div>
        {view === "table" && (
          <div className="flex items-center gap-2">
            <Switch id="grouped" checked={grouped} onCheckedChange={setGrouped} />
            <Label htmlFor="grouped">按项目分组</Label>
          </div>
        )}
        {view === "table" && <div className="ml-auto hidden md:block">{cols.menu}</div>}
      </div>

      {view === "table" && sel.length > 0 && (
        <div className="mb-5 flex flex-wrap items-center gap-2 rounded-xl border bg-muted/40 px-4 py-3">
          <span>已选 <b>{sel.length}</b> 个</span>
          <Button size="xs" variant="outline" onClick={() => batch(true)}><LogIn /> 加入代理</Button>
          <Button size="xs" variant="outline" onClick={() => batch(false)}><LogOut /> 移出代理</Button>
          <Button size="xs" variant="outline" onClick={() => sel.forEach((c) => restart.mutate(c))}><RotateCw /> 重启</Button>
          <Button size="xs" variant="ghost" className="ml-auto" onClick={() => setSelected(new Set())}><X /> 取消</Button>
        </div>
      )}

      {containers.isPending ? (
        <ListSkeleton rows={10} />
      ) : containers.error ? (
        <ErrorState error={containers.error} onRetry={() => void containers.refetch()} />
      ) : all.length === 0 ? (
        <EmptyState icon={Boxes} title="没有发现容器" description="确认 dockferry-core 已挂载 /var/run/docker.sock" />
      ) : (
        <>
          {view === "canvas" && (
            <div className="hidden md:block">
              <TopologyCanvas
                containers={all}
                network={net.data}
                searchQuery={q}
                onlyProxied={onlyProxied}
                repairing={repair.isPending}
                onRepairNetwork={() => repair.mutate(undefined)}
                onToggleProxy={(c, enabled) => mutation.mutate({ c, enabled, outbound: c.outbound })}
                onChangeOutbound={(c, outbound) => mutation.mutate({ c, enabled: true, outbound })}
                onInjectDns={(c) => setDnsTarget(c)}
                onRestart={(c) => restart.mutate(c)}
                onOpenDetail={(c) => setOpenId(c.id)}
              />
            </div>
          )}

          {/* 表格视图（或在手机端始终以卡片列表呈现） */}
          <div className={cn(view === "canvas" && "md:hidden")}>
            {list.length === 0 ? (
              <EmptyState icon={Boxes} title="没有匹配的容器" description="调整筛选条件" />
            ) : (
              <div className="space-y-5">
          {groups.map((g) => {
            const isCollapsed = collapsed.has(g.key);
            return (
              <div key={g.key} className="overflow-hidden rounded-xl border bg-card">
                {grouped && (
                  <button
                    type="button"
                    className="flex w-full items-center gap-2 border-b px-4 py-3.5 text-left"
                    onClick={() => setCollapsed((s) => { const n = new Set(s); if (n.has(g.key)) n.delete(g.key); else n.add(g.key); return n; })}
                  >
                    <ChevronRight className={cn("size-4 transition-transform", !isCollapsed && "rotate-90")} />
                    <span className="font-medium">{g.key}</span>
                    <span className="text-xs text-muted-foreground">{g.items.length} 个 · {g.items.filter((c) => c.proxied).length} 个走代理</span>
                  </button>
                )}
                {!isCollapsed && (
                  <>
                    {/* 桌面：表格 */}
                    <Table className="hidden table-fixed md:table">
                      <TableHeader>
                        <TableRow>
                          <TableHead className="w-12" />
                          <TableHead>容器</TableHead>
                          <TableHead className="w-32">状态</TableHead>
                          {cols.show("ip") && <TableHead className="w-40">IP</TableHead>}
                          {cols.show("networks") && <TableHead className="w-56">网络</TableHead>}
                          {cols.show("speed") && <TableHead className="w-32">实时速率</TableHead>}
                          {cols.show("outbound") && <TableHead className="w-52">出站</TableHead>}
                          <TableHead className="w-24 text-center">走代理</TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {g.items.map((c) => (
                          <TableRow key={c.id} className="cursor-pointer" onClick={() => setOpenId(c.id)} data-state={selected.has(c.id) ? "selected" : undefined}>
                            <TableCell onClick={(e) => e.stopPropagation()}><Checkbox checked={selected.has(c.id)} onCheckedChange={() => toggleSel(c.id)} aria-label="选择" /></TableCell>
                            <TableCell>
                              <span className="block truncate font-medium" title={c.image}>{c.name}</span>
                            </TableCell>
                            <TableCell><StatusBadge status={c.state} /></TableCell>
                            {cols.show("ip") && <TableCell><Mono className="text-muted-foreground">{ipOf(c)}</Mono></TableCell>}
                            {cols.show("networks") && (
                              <TableCell>
                                <div className="flex flex-wrap items-center gap-1">
                                  {c.networks.map((n) => (
                                    <Badge key={n.name} variant={n.proxy ? "default" : "secondary"}>{n.name}</Badge>
                                  ))}
                                </div>
                              </TableCell>
                            )}
                            {cols.show("speed") && (
                              <TableCell>
                                <SpeedText bps={c.downSpeed} direction="down" className="text-xs" />
                              </TableCell>
                            )}
                            {cols.show("outbound") && (
                              <TableCell onClick={(e) => e.stopPropagation()}>
                                <OutboundSelect size="sm" allowRule allowBlock={false} value={c.outbound} disabled={!c.proxied} onChange={(v) => mutation.mutate({ c, enabled: true, outbound: v })} />
                              </TableCell>
                            )}
                            <TableCell className="text-center" onClick={(e) => e.stopPropagation()}>
                              <ContainerProxyToggle container={c} onToggle={(v) => mutation.mutate({ c, enabled: v, outbound: c.outbound })} />
                            </TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                    {/* 手机：卡片 */}
                    <div className="divide-y md:hidden">
                      {g.items.map((c) => (
                        <div key={c.id} className="flex items-center gap-3 px-4 py-4" onClick={() => setOpenId(c.id)}>
                          <div className="min-w-0 flex-1">
                            <div className="flex items-center gap-2">
                              <StatusBadge status={c.state} hideLabel />
                              <span className="truncate font-medium">{c.name}</span>
                            </div>
                            <div className="mt-0.5 flex items-center gap-2 text-xs text-muted-foreground">
                              <Mono>{ipOf(c)}</Mono>
                              <SpeedText bps={c.downSpeed} direction="down" />
                            </div>
                          </div>
                          <div onClick={(e) => e.stopPropagation()}>
                            <ContainerProxyToggle container={c} onToggle={(v) => mutation.mutate({ c, enabled: v, outbound: c.outbound })} />
                          </div>
                        </div>
                      ))}
                    </div>
                  </>
                )}
              </div>
            );
          })}
              </div>
            )}
          </div>
        </>
      )}
      <ContainerDrawer id={openId} onOpenChange={(v) => !v && setOpenId(null)} onIdChange={(nextId) => setOpenId(nextId)} />
      <DnsInjectDialog
        container={dnsTarget}
        gateway={net.data?.gateway}
        networkName={net.data?.name}
        open={!!dnsTarget}
        onOpenChange={(v) => !v && setDnsTarget(null)}
        onJoinProxy={(c) => mutation.mutate({ c, enabled: true, outbound: c.outbound })}
        onSuccess={(newId) => {
          if (openId && dnsTarget && openId === dnsTarget.id) setOpenId(newId);
        }}
      />
        </>
      )}
    </>
  );
}
