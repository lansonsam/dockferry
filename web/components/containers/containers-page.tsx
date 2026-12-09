"use client";

import { useMemo, useState } from "react";
import { useSearchParams, useRouter, usePathname } from "next/navigation";
import { Boxes, ChevronRight, LogIn, LogOut, RotateCw, Search, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Label } from "@/components/ui/label";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { PageHeader } from "@/components/common/page-header";
import { StatusBadge } from "@/components/common/status-badge";
import { Mono, SpeedText } from "@/components/common/format";
import { OutboundSelect } from "@/components/common/outbound-select";
import { EmptyState, ErrorState, ListSkeleton } from "@/components/common/empty-state";
import { useContainers } from "@/hooks/queries";
import type { Container } from "@/schemas/container";
import { cn } from "@/lib/utils";
import { ContainerProxyToggle, useContainerProxy } from "./container-proxy-toggle";
import { ContainerDrawer } from "./container-drawer";
import { useColumnToggle } from "@/components/common/column-toggle";

function ipOf(c: Container) {
  return c.networks.find((n) => n.proxy)?.ip ?? c.networks[0]?.ip ?? "—";
}

export function ContainersPage() {
  const params = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  const containers = useContainers();
  const { mutation, restart } = useContainerProxy();
  const [q, setQ] = useState("");
  const [onlyProxied, setOnlyProxied] = useState(false);
  const [grouped, setGrouped] = useState(true);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set());
  const openId = params.get("open");
  const cols = useColumnToggle({ ip: "IP", networks: "网络", speed: "实时速率", outbound: "出站" }, ["ip", "outbound"]);
  const setOpenId = (id: string | null) => router.replace(id ? `${pathname}?open=${id}` : pathname, { scroll: false });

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
        title="容器列表"
        description={containers.data ? `${all.length} 个容器 · ${all.filter((c) => c.proxied).length} 个走代理` : undefined}
      />
      <div className="mb-6 flex flex-wrap items-center gap-5">
        <div className="relative w-full sm:w-72">
          <Search className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input data-page-search value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索容器" className="pl-9" />
        </div>
        <div className="flex items-center gap-2">
          <Switch id="only-proxied" checked={onlyProxied} onCheckedChange={setOnlyProxied} />
          <Label htmlFor="only-proxied">只看走代理</Label>
        </div>
        <div className="flex items-center gap-2">
          <Switch id="grouped" checked={grouped} onCheckedChange={setGrouped} />
          <Label htmlFor="grouped">按项目分组</Label>
        </div>
        <div className="ml-auto hidden md:block">{cols.menu}</div>
      </div>

      {sel.length > 0 && (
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
      ) : list.length === 0 ? (
        <EmptyState icon={Boxes} title={all.length ? "没有匹配的容器" : "没有发现容器"} description={all.length ? "调整筛选条件" : "确认 dockferry-core 已挂载 /var/run/docker.sock"} />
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
      <ContainerDrawer id={openId} onOpenChange={(v) => !v && setOpenId(null)} />
    </>
  );
}
