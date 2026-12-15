"use client";

import { useSpeed } from "@/components/common/speed-progress";

import { useMemo, useState } from "react";
import { usePathname, useRouter, useSearchParams } from "next/navigation";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import {
  Activity,
  ClipboardPaste,
  LayoutGrid,
  List,
  Loader2,
  MoreHorizontal,
  Pencil,
  Plus,
  Power,
  PowerOff,
  QrCode,
  Rss,
  Search,
  Server,
  Trash2,
  X,
  Zap,
} from "lucide-react";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { PageHeader } from "@/components/common/page-header";
import { LatencyPill } from "@/components/common/latency-pill";
import { Mono } from "@/components/common/format";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { CardsSkeleton, EmptyState, ErrorState } from "@/components/common/empty-state";
import { useNodes, useSubscriptions } from "@/hooks/queries";
import { useDraftMutation } from "@/hooks/use-api";
import { nodesApi } from "@/lib/api/proxies";
import { qk } from "@/lib/query-keys";
import { PROTOCOL_LABEL, PROTOCOLS, normalizeRegion, regionOf, type Node, type NodeInput, type OptionalNodeSecret } from "@/schemas/node";
import { CountryFlag } from "@/components/common/country-flag";
import { ProtocolBadge, ProtocolIcon } from "@/components/common/protocol-badge";
import { useColumnToggle } from "@/components/common/column-toggle";
import { useUiStore } from "@/stores/ui-store";
import { cn, formatRelative } from "@/lib/utils";
import { NodeForm } from "./node-form";
import { NodeImportDialog } from "./node-import-dialog";
import { ExportDialog } from "./export-dialog";
import { SubscriptionsPage } from "./subscriptions-page";
import { SpeedTestPage } from "@/components/speedtest/speed-test-page";

const ALL = "__all";

export function NodesPage() {
  const qc = useQueryClient();
  const router = useRouter();
  const pathname = usePathname();
  const params = useSearchParams();
  const nodes = useNodes();
  const { data: subs } = useSubscriptions();
  const view = useUiStore((s) => s.nodeView);
  const setView = useUiStore((s) => s.setNodeView);

  const rawTab = params.get("tab");
  const tab = rawTab === "speedtest" ? "speedtest" : rawTab === "subscriptions" ? "subscriptions" : "nodes";
  const setTab = (next: string) => {
    const sp = new URLSearchParams(params.toString());
    if (next === "speedtest" || next === "subscriptions") sp.set("tab", next);
    else sp.delete("tab");
    const qs = sp.toString();
    router.replace(qs ? `${pathname}?${qs}` : pathname, { scroll: false });
  };

  const [q, setQ] = useState(params.get("q") ?? "");
  const [sub, setSub] = useState(ALL);
  const [proto, setProto] = useState(ALL);
  const [region, setRegion] = useState(ALL);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const { test, progress, global: speedGlobal } = useSpeed();
  const testing = progress?.kind === "nodes" || progress?.kind === "global" ? progress.pending : new Set<string>();
  const globalRunning = speedGlobal.run.phase === "running";
  const [formOpen, setFormOpen] = useState(false);
  const [editing, setEditing] = useState<Node | null>(null);
  const [importOpen, setImportOpen] = useState(false);
  const [exportIds, setExportIds] = useState<string[] | null>(null);
  const [deleting, setDeleting] = useState<Node[] | null>(null);
  const cols = useColumnToggle({ protocol: "协议", server: "地址", source: "来源", tested: "测速时间" }, ["protocol"]);

  const availableRegions = useMemo(() => {
    const counts = new Map<string, number>();
    for (const n of nodes.data ?? []) {
      // 统计与筛选共用同一规范化（trim + 大写 + UK→GB）：带空格 / 小写 / UK 的地区能计数也能选中。
      const code = normalizeRegion(n.region);
      if (!code) continue;
      counts.set(code, (counts.get(code) ?? 0) + 1);
    }
    return [...counts.entries()]
      .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
      .map(([code, count]) => ({ code, name: regionOf(code).name, count }));
  }, [nodes.data]);

  const filtered = useMemo(() => {
    const kw = q.trim().toLowerCase();
    return (nodes.data ?? []).filter(
      (n) =>
        (!kw || n.name.toLowerCase().includes(kw) || n.server.toLowerCase().includes(kw)) &&
        (sub === ALL || (sub === "manual" ? n.subscriptionId === null : n.subscriptionId === sub)) &&
        (proto === ALL || n.protocol === proto) &&
        (region === ALL || normalizeRegion(n.region) === region),
    );
  }, [nodes.data, q, sub, proto, region]);

  const subName = (id: string | null) => (id ? (subs?.find((s) => s.id === id)?.name ?? "订阅") : "手动");

  // 乐观更新：开关立即翻转，失败回滚
  const toggle = useMutation({
    mutationFn: ({ ids, enabled }: { ids: string[]; enabled: boolean }) => Promise.all(ids.map((id) => nodesApi.update(id, { enabled }))),
    onMutate: async ({ ids, enabled }) => {
      await qc.cancelQueries({ queryKey: qk.nodes.list() });
      const prev = qc.getQueryData<Node[]>(qk.nodes.list());
      qc.setQueryData<Node[]>(qk.nodes.list(), (old) => old?.map((n) => (ids.includes(n.id) ? { ...n, enabled } : n)));
      return { prev };
    },
    onError: (e, _v, ctx) => {
      if (ctx?.prev) qc.setQueryData(qk.nodes.list(), ctx.prev);
      toast.error(`操作失败，已回滚：${e.message}`);
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: qk.nodes.all });
      void qc.invalidateQueries({ queryKey: qk.config.pending() });
    },
  });

  const save = useDraftMutation(
    ({ input, clearSecret }: { input: NodeInput; clearSecret?: OptionalNodeSecret }) => {
      if (!editing) return nodesApi.create(input);
      return nodesApi.update(editing.id, clearSecret ? { ...input, [clearSecret]: null } : input);
    },
    { invalidate: [qk.nodes.all, qk.groups.all], success: (n) => `已保存节点「${n.name}」`, onSuccess: () => setFormOpen(false) },
  );
  const remove = useDraftMutation((ns: Node[]) => Promise.all(ns.map((n) => nodesApi.remove(n.id))), {
    invalidate: [qk.nodes.all, qk.groups.all],
    success: (_, ns) => `已删除 ${ns.length} 个节点`,
    onSuccess: () => setSelected(new Set()),
  });

  const selIds = [...selected].filter((id) => filtered.some((n) => n.id === id));
  const measurable = filtered.filter((n) => n.enabled && selected.has(n.id)).map((n) => n.id);
  const allSelected = filtered.length > 0 && selIds.length === filtered.length;
  const toggleSel = (id: string) =>
    setSelected((s) => {
      const n = new Set(s);
      if (n.has(id)) n.delete(id);
      else n.add(id);
      return n;
    });

  const openEdit = (n: Node | null) => {
    setEditing(n);
    setFormOpen(true);
  };

  const menu = (n: Node) => (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon-xs" aria-label="更多操作">
          <MoreHorizontal />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuItem onClick={() => openEdit(n)}>
          <Pencil /> 编辑
        </DropdownMenuItem>
        <DropdownMenuItem disabled={!n.enabled} onClick={() => void test([n.id])}>
          <Zap /> 测速
        </DropdownMenuItem>
        <DropdownMenuItem onClick={() => setExportIds([n.id])}>
          <QrCode /> 分享链接 / 二维码
        </DropdownMenuItem>
        <DropdownMenuSeparator />
        <DropdownMenuItem variant="destructive" onClick={() => setDeleting([n])}>
          <Trash2 /> 删除
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );

  return (
    <>
      <PageHeader
        title="节点与订阅"
        description={
          tab === "speedtest"
            ? "一次检测全部节点、策略组与 DNS 上游的连通性和延迟，切回列表继续后台运行"
            : tab === "subscriptions"
              ? "自动拉取、过滤并更新远程机场订阅"
              : nodes.data
                ? `${nodes.data.length} 个节点 · ${nodes.data.filter((n) => n.enabled).length} 个启用`
                : undefined
        }
        actions={
          tab === "nodes" ? (
            <>
              <Button variant="outline" onClick={() => void test(filtered.filter((n) => n.enabled).map((n) => n.id))} disabled={progress?.phase === "running" || !filtered.some((n) => n.enabled)}>
                {testing.size > 0 ? <Loader2 className="animate-spin" /> : <Zap />} 快速测速
              </Button>
              <Button variant="outline" onClick={() => setImportOpen(true)}>
                <ClipboardPaste /> 导入
              </Button>
              <Button onClick={() => openEdit(null)}>
                <Plus /> 添加节点
              </Button>
            </>
          ) : undefined
        }
      />

      <div className="mb-6 flex items-center justify-between gap-3">
        <Tabs value={tab} onValueChange={setTab}>
          <TabsList>
            <TabsTrigger value="nodes" className="gap-1.5 px-3.5">
              <Server className="size-3.5" /> 节点列表
            </TabsTrigger>
            <TabsTrigger value="subscriptions" className="gap-1.5 px-3.5">
              <Rss className="size-3.5" /> 订阅管理
              {subs && <span className="font-mono text-xs text-muted-foreground">{subs.length}</span>}
            </TabsTrigger>
            <TabsTrigger value="speedtest" className="gap-1.5 px-3.5">
              <Activity className={cn("size-3.5", globalRunning && "animate-pulse text-sky-500")} /> 全局测速
              {globalRunning && <span className="size-1.5 rounded-full bg-sky-500 motion-safe:animate-ping" />}
            </TabsTrigger>
          </TabsList>
        </Tabs>
      </div>

      {tab === "speedtest" ? (
        <SpeedTestPage embedded />
      ) : tab === "subscriptions" ? (
        <SubscriptionsPage embedded />
      ) : (
        <>
          <div className="mb-6 flex flex-wrap items-center gap-3">
        <div className="relative w-full sm:w-72">
          <Search className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input data-page-search value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索节点" className="pl-9" />
        </div>
        <Select value={sub} onValueChange={setSub}>
          <SelectTrigger><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL}>全部来源</SelectItem>
            <SelectItem value="manual">手动添加</SelectItem>
            {subs?.map((s) => <SelectItem key={s.id} value={s.id}>{s.name}</SelectItem>)}
          </SelectContent>
        </Select>
        <Select value={proto} onValueChange={setProto}>
          <SelectTrigger><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL}>全部协议</SelectItem>
            {PROTOCOLS.map((p) => (
              <SelectItem key={p} value={p}>
                <span className="inline-flex items-center gap-1.5">
                  <ProtocolIcon protocol={p} /> {PROTOCOL_LABEL[p]}
                </span>
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Select value={region} onValueChange={setRegion}>
          <SelectTrigger><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL}>全部地区</SelectItem>
            {availableRegions.map((r) => (
              <SelectItem key={r.code} value={r.code}>
                <CountryFlag code={r.code} /> {r.name}
                <span className="ml-1 font-mono text-xs text-muted-foreground">({r.count})</span>
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <div className="ml-auto flex items-center gap-2">
          {view === "table" && cols.menu}
          <ToggleGroup type="single" variant="outline" value={view} onValueChange={(v) => v && setView(v as "card" | "table")}>
            <ToggleGroupItem value="card" aria-label="卡片视图"><LayoutGrid /></ToggleGroupItem>
            <ToggleGroupItem value="table" aria-label="表格视图"><List /></ToggleGroupItem>
          </ToggleGroup>
        </div>
      </div>

      {selIds.length > 0 && (
        <div className="mb-5 flex flex-wrap items-center gap-2 rounded-xl border bg-muted/40 px-4 py-3">
          <span className="mr-2">已选 <b className="tabular-nums">{selIds.length}</b> 个</span>
          <Button size="sm" variant="outline" disabled={!measurable.length || progress?.phase === "running"} onClick={() => void test(measurable)}><Zap /> 测速</Button>
          <Button size="sm" variant="outline" onClick={() => toggle.mutate({ ids: selIds, enabled: true })}><Power /> 启用</Button>
          <Button size="sm" variant="outline" onClick={() => toggle.mutate({ ids: selIds, enabled: false })}><PowerOff /> 禁用</Button>
          <Button size="sm" variant="outline" onClick={() => setExportIds(selIds)}><QrCode /> 导出</Button>
          <Button size="sm" variant="destructive" onClick={() => setDeleting(filtered.filter((n) => selIds.includes(n.id)))}><Trash2 /> 删除</Button>
          <Button size="sm" variant="ghost" className="ml-auto" onClick={() => setSelected(new Set())}><X /> 取消</Button>
        </div>
      )}

      {nodes.isPending ? (
        <CardsSkeleton count={9} />
      ) : nodes.error ? (
        <ErrorState error={nodes.error} onRetry={() => void nodes.refetch()} />
      ) : (nodes.data ?? []).length === 0 ? (
        <EmptyState title="还没有节点" description="添加订阅，或粘贴分享链接">
          <Button variant="outline" onClick={() => setTab("subscriptions")}><Rss /> 添加订阅</Button>
          <Button onClick={() => setImportOpen(true)}><ClipboardPaste /> 粘贴链接</Button>
        </EmptyState>
      ) : filtered.length === 0 ? (
        <EmptyState icon={Search} title="没有匹配的节点" />
      ) : view === "card" ? (
        <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-3">
          {filtered.map((n) => (
            <div
              key={n.id}
              className={cn(
                "group relative rounded-xl border bg-card p-5 transition-colors hover:border-foreground/20",
                !n.enabled && "opacity-50",
                selected.has(n.id) && "border-foreground/40",
              )}
            >
              <div className="flex items-center gap-3">
                {/* 国旗位置：悬停或批量选择时换成复选框，不额外占宽度 */}
                <span className="relative flex h-4 w-[18px] shrink-0 items-center justify-center">
                  <CountryFlag code={n.region} className={cn(selIds.length > 0 ? "invisible" : "group-hover:invisible")} />
                  <Checkbox
                    checked={selected.has(n.id)}
                    onCheckedChange={() => toggleSel(n.id)}
                    className={cn("absolute", selIds.length === 0 && "invisible group-hover:visible")}
                    aria-label="选择"
                  />
                </span>
                <span className="min-w-0 flex-1 truncate font-medium" title={`${n.server}:${n.port}`}>{n.name}</span>
                {menu(n)}
              </div>
              <div className="mt-4 flex items-center gap-2">
                <ProtocolBadge protocol={n.protocol} className="text-[11px]" />
                <span className="truncate text-xs text-muted-foreground">
                  {subName(n.subscriptionId)}
                </span>
                <div className="ml-auto flex items-center gap-3">
                  <LatencyPill ms={n.latency} loading={testing.has(n.id)} onTest={n.enabled ? () => void test([n.id]) : undefined} />
                  <Switch checked={n.enabled} onCheckedChange={(v) => toggle.mutate({ ids: [n.id], enabled: v })} aria-label="启用" />
                </div>
              </div>
            </div>
          ))}
        </div>
      ) : (
        <div className="overflow-hidden rounded-xl border bg-card">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-10">
                  <Checkbox checked={allSelected} onCheckedChange={(v) => setSelected(v ? new Set(filtered.map((n) => n.id)) : new Set())} aria-label="全选" />
                </TableHead>
                <TableHead>名称</TableHead>
                {cols.show("protocol") && <TableHead>协议</TableHead>}
                {cols.show("server") && <TableHead>地址</TableHead>}
                {cols.show("source") && <TableHead>来源</TableHead>}
                <TableHead>延迟</TableHead>
                {cols.show("tested") && <TableHead>测速时间</TableHead>}
                <TableHead className="w-16">启用</TableHead>
                <TableHead className="w-12" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {filtered.map((n) => (
                <TableRow key={n.id} className={cn(!n.enabled && "opacity-50")} data-state={selected.has(n.id) ? "selected" : undefined}>
                  <TableCell><Checkbox checked={selected.has(n.id)} onCheckedChange={() => toggleSel(n.id)} aria-label="选择" /></TableCell>
                  <TableCell>
                    <span className="inline-flex items-center gap-2.5 font-medium">
                      <CountryFlag code={n.region} /> {n.name}
                    </span>
                  </TableCell>
                  {cols.show("protocol") && <TableCell><ProtocolBadge protocol={n.protocol} /></TableCell>}
                  {cols.show("server") && <TableCell><Mono className="text-muted-foreground">{n.server}:{n.port}</Mono></TableCell>}
                  {cols.show("source") && <TableCell className="text-muted-foreground">{subName(n.subscriptionId)}</TableCell>}
                  <TableCell><LatencyPill ms={n.latency} loading={testing.has(n.id)} onTest={n.enabled ? () => void test([n.id]) : undefined} /></TableCell>
                  {cols.show("tested") && <TableCell className="text-xs text-muted-foreground">{formatRelative(n.testedAt)}</TableCell>}
                  <TableCell><Switch checked={n.enabled} onCheckedChange={(v) => toggle.mutate({ ids: [n.id], enabled: v })} /></TableCell>
                  <TableCell>{menu(n)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
              </Table>
            </div>
          )}
        </>
      )}

      <NodeForm open={formOpen} onOpenChange={setFormOpen} initial={editing} onSubmit={(input, clearSecret) => save.mutate({ input, clearSecret })} pending={save.isPending} />
      <NodeImportDialog open={importOpen} onOpenChange={setImportOpen} />
      <ExportDialog ids={exportIds ?? []} open={!!exportIds} onOpenChange={(v) => !v && setExportIds(null)} />
      <ConfirmDialog
        open={!!deleting}
        onOpenChange={(v) => !v && setDeleting(null)}
        title={deleting?.length === 1 ? `删除节点「${deleting[0].name}」？` : `删除 ${deleting?.length ?? 0} 个节点？`}
        description="也会从引用它的策略组中移除。"
        confirmLabel="删除"
        onConfirm={() => deleting && remove.mutateAsync(deleting)}
      />
    </>
  );
}
