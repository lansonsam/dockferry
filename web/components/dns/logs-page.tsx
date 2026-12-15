"use client";

import { useMemo, useState } from "react";
import type { ColumnDef } from "@tanstack/react-table";
import { Ban, Eraser, MoreHorizontal, Pause, Play, Route, ShieldCheck } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { PageHeader } from "@/components/common/page-header";
import { LiveTable } from "@/components/common/live-table";
import { Mono } from "@/components/common/format";
import { OutboundSelect } from "@/components/common/outbound-select";
import { useDnsConfig } from "@/hooks/queries";
import { useDraftMutation } from "@/hooks/use-api";
import { useHotkeys } from "@/hooks/use-hotkeys";
import { useDnsStream } from "@/lib/ws/channels";
import { rulesApi } from "@/lib/api/proxies";
import { qk } from "@/lib/query-keys";
import { useLogStore } from "@/stores/log-store";
import type { DnsLog, DnsLogStatus } from "@/schemas/dns";
import { cn, formatClock } from "@/lib/utils";
import { useDnsConfigMutation } from "./dns-config-form";
import { DnsEmpty } from "./dns-empty";

const STATUS: Record<DnsLogStatus, { label: string; cls: string }> = {
  ok: { label: "正常", cls: "bg-success" },
  cached: { label: "缓存", cls: "bg-muted-foreground/50" },
  blocked: { label: "拦截", cls: "bg-destructive" },
  fakeip: { label: "FakeIP", cls: "bg-foreground" },
  error: { label: "错误", cls: "bg-warning" },
};
const ALL = "__all";

export function DnsLogsPage({ embedded }: { embedded?: boolean } = {}) {
  const paused = useLogStore((s) => s.paused.dns);
  const togglePaused = useLogStore((s) => s.togglePaused);
  const { items, buffered, clear, channelStatus } = useDnsStream(paused);
  const [kw, setKw] = useState("");
  const [status, setStatus] = useState(ALL);
  const [client, setClient] = useState(ALL);
  const filtered = !!kw || status !== ALL || client !== ALL;
  const [ruleFor, setRuleFor] = useState<string | null>(null);
  const [outbound, setOutbound] = useState("节点选择");
  const { data: dnsConfig } = useDnsConfig();
  const cfgMut = useDnsConfigMutation();
  const addRule = useDraftMutation((domain: string) => rulesApi.create({ type: "domain", values: [domain], logicalMode: "and", conditions: [], invert: false, outbound, note: "从 DNS 日志添加", enabled: true }), {
    invalidate: [qk.rules.all],
    success: (_, d) => `已为 ${d} 添加路由规则`,
    onSuccess: () => setRuleFor(null),
  });

  useHotkeys({ space: () => togglePaused("dns") });

  const clients = useMemo(() => [...new Set(items.map((i) => i.client ?? i.clientIp))].sort(), [items]);
  const rows = useMemo(
    () => items.filter((i) => (status === ALL || i.status === status) && (client === ALL || (i.client ?? i.clientIp) === client)),
    [items, status, client],
  );

  const block = (d: string) => dnsConfig && cfgMut.mutate({ customBlock: [...new Set([...dnsConfig.customBlock, d])] });
  const allow = (d: string) => dnsConfig && cfgMut.mutate({ customAllow: [...new Set([...dnsConfig.customAllow, d])] });

  const columns = useMemo<ColumnDef<DnsLog, unknown>[]>(
    () => [
      { id: "time", header: "时间", accessorKey: "time", size: 96, cell: ({ row }) => <Mono className="text-muted-foreground">{formatClock(row.original.time)}</Mono> },
      {
        id: "client",
        header: "客户端",
        accessorFn: (r) => r.client ?? r.clientIp,
        size: 170,
        cell: ({ row }) => (
          <span className="truncate" title={row.original.clientIp}>
            {row.original.client ?? <Mono>{row.original.clientIp}</Mono>}
            {row.original.client && <Mono className="ml-1.5 text-xs text-muted-foreground">{row.original.clientIp}</Mono>}
          </span>
        ),
      },
      { id: "domain", header: "域名", accessorKey: "domain", size: 240, meta: { grow: true }, cell: ({ row }) => <Mono className="truncate">{row.original.domain}</Mono> },
      { id: "qtype", header: "类型", accessorKey: "qtype", size: 64, cell: ({ getValue }) => <Mono className="text-muted-foreground">{String(getValue())}</Mono> },
      { id: "upstream", header: "上游", accessorKey: "upstream", size: 130, cell: ({ getValue }) => <span className="truncate text-muted-foreground">{String(getValue())}</span> },
      { id: "duration", header: "耗时", accessorKey: "durationMs", size: 72, meta: { align: "right" }, cell: ({ getValue }) => <Mono>{String(getValue())} ms</Mono> },
      { id: "answer", header: "结果", accessorKey: "answer", size: 160, cell: ({ getValue }) => <Mono className="truncate text-muted-foreground">{String(getValue())}</Mono> },
      {
        id: "status",
        header: "状态",
        accessorKey: "status",
        size: 76,
        cell: ({ row }) => (
          <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
            <span className={cn("size-1.5 rounded-full", STATUS[row.original.status].cls)} />
            {STATUS[row.original.status].label}
          </span>
        ),
      },
      {
        id: "actions",
        header: "",
        size: 44,
        enableSorting: false,
        cell: ({ row }) => (
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button size="icon-xs" variant="ghost" aria-label="操作"><MoreHorizontal /></Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuItem variant="destructive" onClick={() => block(row.original.domain)}><Ban /> 拦截此域名</DropdownMenuItem>
              <DropdownMenuItem onClick={() => allow(row.original.domain)}><ShieldCheck /> 加入白名单</DropdownMenuItem>
              <DropdownMenuItem onClick={() => setRuleFor(row.original.domain)}><Route /> 添加路由规则</DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        ),
      },
    ],
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [dnsConfig],
  );

  const actionButtons = (
    <>
      <Button variant={paused ? "default" : "outline"} size="sm" onClick={() => togglePaused("dns")}>
        {paused ? <Play /> : <Pause />} {paused ? `继续${buffered ? `（${buffered} 条新记录）` : ""}` : "暂停"}
      </Button>
      <Button variant="outline" size="sm" onClick={clear}><Eraser /> 清屏</Button>
    </>
  );

  return (
    <>
      {!embedded && (
        <PageHeader
          title="查询日志"
          description="实时查询 · 空格键暂停"
          actions={actionButtons}
        />
      )}
      <div className="mb-4 flex flex-wrap items-center gap-3">
        <Input data-page-search value={kw} onChange={(e) => setKw(e.target.value)} placeholder="筛选域名 / 客户端 / 结果" className="w-full font-mono sm:w-72" />
        <Select value={status} onValueChange={setStatus}>
          <SelectTrigger size="sm"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL}>全部状态</SelectItem>
            {Object.entries(STATUS).map(([k, v]) => <SelectItem key={k} value={k}>{v.label}</SelectItem>)}
          </SelectContent>
        </Select>
        <Select value={client} onValueChange={setClient}>
          <SelectTrigger size="sm"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL}>全部客户端</SelectItem>
            {clients.map((c) => <SelectItem key={c} value={c}>{c}</SelectItem>)}
          </SelectContent>
        </Select>
        <div className="ml-auto flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
          {(["blocked", "cached", "fakeip"] as const).map((s) => (
            <Badge key={s} variant="outline" className="font-mono">{STATUS[s].label} {items.filter((i) => i.status === s).length}</Badge>
          ))}
          {embedded && actionButtons}
        </div>
      </div>
      {channelStatus === "reconnecting" && <p role="status" className="mb-2 text-sm text-warning">DNS 日志连接已断开，正在重连。请确认反向代理支持 /ws/dns 的 WebSocket 连接。</p>}
      {channelStatus === "invalid" && <p role="alert" className="mb-2 text-sm text-warning">收到的 DNS 日志格式不兼容，请检查面板和 core 版本。</p>}
      <LiveTable
        rows={rows} columns={columns} getRowId={(r) => r.id} globalFilter={kw}
        initialHidden={["qtype", "upstream", "answer"]} minWidth={760}
        empty={
          paused ? <p className="text-center text-sm text-muted-foreground">已暂停</p>
          : filtered ? (
            <div className="text-center text-sm text-muted-foreground">
              没有符合筛选条件的查询
              <Button size="sm" variant="link" onClick={() => { setKw(""); setClient(ALL); setStatus(ALL); }}>清除筛选</Button>
            </div>
          ) : channelStatus === "open" ? <DnsEmpty />
          : <p className="text-center text-sm text-muted-foreground">{channelStatus === "connecting" ? "正在连接查询日志…" : "暂无可显示的记录"}</p>
        }
      />
      <Dialog open={!!ruleFor} onOpenChange={(v) => !v && setRuleFor(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>添加路由规则</DialogTitle>
            <DialogDescription>
              为 <Mono>{ruleFor}</Mono> 添加一条 domain 规则（追加到规则列表末尾，可在路由规则页拖到更靠前的位置）
            </DialogDescription>
          </DialogHeader>
          <OutboundSelect value={outbound} onChange={setOutbound} className="w-full" />
          <DialogFooter>
            <Button variant="outline" onClick={() => setRuleFor(null)}>取消</Button>
            <Button onClick={() => ruleFor && addRule.mutate(ruleFor)} disabled={addRule.isPending}>添加到草稿</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}
