"use client";

import { useEffect, useMemo, useState } from "react";
import type { ColumnDef } from "@tanstack/react-table";
import { toast } from "sonner";
import { Pause, Play, Unplug, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Badge } from "@/components/ui/badge";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { PageHeader, StatCard } from "@/components/common/page-header";
import { LiveTable } from "@/components/common/live-table";
import { ByteText, Mono, SpeedText } from "@/components/common/format";
import { OutboundTag } from "@/components/common/outbound-select";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { useConnectionsStream } from "@/lib/ws/channels";
import { connectionsApi } from "@/lib/api/system";
import { useLogStore } from "@/stores/log-store";
import { useHotkeys } from "@/hooks/use-hotkeys";
import type { Connection } from "@/schemas/monitor";
import { formatDuration, formatNumber } from "@/lib/utils";

const ALL = "__all";
const matches = (c: Connection, value: string) => {
  const kw = value.toLowerCase();
  return [c.host, c.destIp, String(c.destPort), c.source ?? "", c.sourceIp, c.rule, c.chain.join(" ")].some((s) => s.toLowerCase().includes(kw));
};

export function ConnectionsPage() {
  const paused = useLogStore((s) => s.paused.connections);
  const togglePaused = useLogStore((s) => s.togglePaused);
  const snap = useConnectionsStream(paused);
  const [kw, setKw] = useState("");
  const [source, setSource] = useState(ALL);
  const [network, setNetwork] = useState(ALL);
  const [closed, setClosed] = useState<Set<string>>(new Set());
  const [confirm, setConfirm] = useState<"all" | "filtered" | null>(null);
  const [now, setNow] = useState(0);
  useHotkeys({ space: () => togglePaused("connections") });
  useEffect(() => {
    const tick = () => setNow(Date.now());
    const t = setInterval(tick, 1000);
    const first = setTimeout(tick, 0);
    return () => (clearInterval(t), clearTimeout(first));
  }, []);

  const all = useMemo(() => (snap?.connections ?? []).filter((c) => !closed.has(c.id)), [snap, closed]);
  const sources = useMemo(() => [...new Set(all.map((c) => c.source ?? c.sourceIp))].sort(), [all]);
  const rows = useMemo(
    () =>
      all.filter((c) => {
        if (source !== ALL && (c.source ?? c.sourceIp) !== source) return false;
        if (network !== ALL && c.network !== network) return false;
        if (kw && !matches(c, kw)) return false;
        return true;
      }),
    [all, source, network, kw],
  );

  const close = async (ids?: string[]) => {
    try {
      const r = ids?.length === 1 ? await connectionsApi.close(ids[0]).then(() => ({ closed: 1 })) : await connectionsApi.closeMany(ids);
      setClosed((s) => new Set([...s, ...(ids ?? all.map((c) => c.id))]));
      toast.success(`已断开 ${r.closed} 个连接`);
    } catch (e) {
      toast.error((e as Error).message);
    }
  };

  const columns = useMemo<ColumnDef<Connection, unknown>[]>(
    () => [
      {
        id: "source",
        header: "来源",
        accessorFn: (c) => c.source ?? c.sourceIp,
        size: 150,
        cell: ({ row }) => (
          <div className="min-w-0 leading-tight">
            <div className="truncate">{row.original.source ?? "—"}</div>
            <Mono className="text-xs text-muted-foreground">{row.original.sourceIp}</Mono>
          </div>
        ),
      },
      {
        id: "dest",
        header: "目标",
        accessorFn: (c) => c.host || c.destIp,
        size: 260,
        meta: { grow: true },
        cell: ({ row }) => (
          <div className="min-w-0 leading-tight">
            <Mono className="block truncate">{row.original.host || row.original.destIp}:{row.original.destPort}</Mono>
            {row.original.host && <Mono className="text-xs text-muted-foreground">{row.original.destIp}</Mono>}
          </div>
        ),
      },
      { id: "network", header: "协议", accessorKey: "network", size: 60, cell: ({ getValue }) => <Mono className="uppercase text-muted-foreground">{String(getValue())}</Mono> },
      { id: "rule", header: "命中规则", accessorKey: "rule", size: 170, cell: ({ getValue }) => <Mono className="truncate text-xs text-muted-foreground">{String(getValue())}</Mono> },
      {
        id: "chain",
        header: "出站链路",
        accessorFn: (c) => c.chain.join(" → "),
        size: 220,
        cell: ({ row }) => (
          <div className="flex min-w-0 items-center gap-1 overflow-hidden">
            <OutboundTag value={row.original.chain[0]} />
            {row.original.chain.length > 1 && <span className="truncate text-xs text-muted-foreground">→ {row.original.chain.at(-1)}</span>}
          </div>
        ),
      },
      { id: "upSpeed", header: "↑ 速率", accessorKey: "upSpeed", size: 96, meta: { align: "right" }, cell: ({ row }) => <SpeedText bps={row.original.upSpeed} /> },
      { id: "downSpeed", header: "↓ 速率", accessorKey: "downSpeed", size: 96, meta: { align: "right" }, cell: ({ row }) => <SpeedText bps={row.original.downSpeed} /> },
      { id: "upload", header: "上传", accessorKey: "upload", size: 84, meta: { align: "right" }, cell: ({ row }) => <ByteText bytes={row.original.upload} className="text-muted-foreground" /> },
      { id: "download", header: "下载", accessorKey: "download", size: 84, meta: { align: "right" }, cell: ({ row }) => <ByteText bytes={row.original.download} /> },
      { id: "start", header: "时长", accessorFn: (c) => -c.start, size: 84, meta: { align: "right" }, cell: ({ row }) => <Mono className="text-muted-foreground">{now ? formatDuration((now - row.original.start) / 1000) : "—"}</Mono> },
      {
        id: "close",
        header: "",
        size: 40,
        enableSorting: false,
        cell: ({ row }) => (
          <Button size="icon-xs" variant="ghost" className="opacity-0 group-hover:opacity-100" aria-label="断开" onClick={() => void close([row.original.id])}>
            <X />
          </Button>
        ),
      },
    ],
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [now],
  );

  const up = rows.reduce((s, c) => s + c.upSpeed, 0);
  const down = rows.reduce((s, c) => s + c.downSpeed, 0);
  const filteredActive = rows.length !== all.length;

  return (
    <>
      <PageHeader
        title="实时连接"
        description="每秒刷新 · 空格键暂停"
        actions={
          <>
            <Button variant={paused ? "default" : "outline"} size="sm" onClick={() => togglePaused("connections")}>
              {paused ? <Play /> : <Pause />} {paused ? "继续" : "暂停"}
            </Button>
            {filteredActive && (
              <Button variant="outline" size="sm" onClick={() => setConfirm("filtered")} disabled={rows.length === 0}>
                <Unplug /> 断开筛选结果（{rows.length}）
              </Button>
            )}
            <Button variant="destructive" size="sm" onClick={() => setConfirm("all")} disabled={all.length === 0}>
              <Unplug /> 断开全部
            </Button>
          </>
        }
      />
      <div className="mb-8 grid gap-5 sm:grid-cols-3">
        <StatCard label="活跃连接" value={formatNumber(rows.length)} hint={filteredActive ? `共 ${all.length}` : undefined} />
        <StatCard label="上传速率" value={<SpeedText bps={up} className="text-chart-up" />} />
        <StatCard label="下载速率" value={<SpeedText bps={down} className="text-chart-down" />} />
      </div>
      <div className="mb-6 flex flex-wrap items-center gap-3">
        <Input data-page-search value={kw} onChange={(e) => setKw(e.target.value)} placeholder="筛选主机、IP、端口、规则、出站" className="w-full font-mono sm:w-80" />
        <Select value={source} onValueChange={setSource}>
          <SelectTrigger size="sm"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL}>全部来源</SelectItem>
            {sources.map((s) => <SelectItem key={s} value={s}>{s}</SelectItem>)}
          </SelectContent>
        </Select>
        <Select value={network} onValueChange={setNetwork}>
          <SelectTrigger size="sm"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value={ALL}>TCP + UDP</SelectItem>
            <SelectItem value="tcp">TCP</SelectItem>
            <SelectItem value="udp">UDP</SelectItem>
          </SelectContent>
        </Select>
        {paused && <Badge variant="outline">已暂停</Badge>}
      </div>
      <LiveTable rows={rows} columns={columns} getRowId={(r) => r.id} rowHeight={54} initialSorting={[{ id: "downSpeed", desc: true }]} initialHidden={["network", "rule", "upSpeed", "upload"]} minWidth={980} />
      <ConfirmDialog
        open={!!confirm}
        onOpenChange={(v) => !v && setConfirm(null)}
        title={confirm === "all" ? `断开全部 ${all.length} 个连接？` : `断开筛选出的 ${rows.length} 个连接？`}
        description="正在进行的下载、流媒体播放会中断，客户端通常会自动重连。"
        confirmText={confirm === "all" ? "断开全部" : undefined}
        confirmLabel="断开"
        onConfirm={() => close(confirm === "all" ? undefined : rows.map((r) => r.id))}
      />
    </>
  );
}
