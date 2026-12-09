"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Area, AreaChart, CartesianGrid, Legend, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import { BarChart3 } from "lucide-react";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { Skeleton } from "@/components/ui/skeleton";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { PageHeader, Section, StatCard } from "@/components/common/page-header";
import { ByteText } from "@/components/common/format";
import { EmptyState, ErrorState } from "@/components/common/empty-state";
import { trafficApi } from "@/lib/api/system";
import { qk } from "@/lib/query-keys";
import type { TrafficGroupBy, TrafficRange } from "@/schemas/monitor";
import { formatBytes, formatPercent } from "@/lib/utils";

const RANGES: { v: TrafficRange; label: string }[] = [
  { v: "24h", label: "按小时（24h）" },
  { v: "7d", label: "近 7 天" },
  { v: "30d", label: "按天（30d）" },
  { v: "12m", label: "按月（12 个月）" },
];
const DIMS: { v: TrafficGroupBy; label: string }[] = [
  { v: "container", label: "容器" },
  { v: "node", label: "节点" },
  { v: "outbound", label: "出站" },
];
const COLORS = ["var(--chart-1)", "var(--chart-2)", "var(--chart-3)", "var(--chart-4)", "var(--chart-5)", "var(--muted-foreground)"];

function tickLabel(t: string, range: TrafficRange) {
  const d = new Date(t);
  if (range === "24h") return `${d.getHours()}:00`;
  if (range === "12m") return `${d.getFullYear() % 100}/${d.getMonth() + 1}`;
  return `${d.getMonth() + 1}/${d.getDate()}`;
}

export function TrafficPage() {
  const [range, setRange] = useState<TrafficRange>("24h");
  const [groupBy, setGroupBy] = useState<TrafficGroupBy>("container");
  const q = useQuery({ queryKey: qk.traffic.history(range, groupBy), queryFn: () => trafficApi.history(range, groupBy) });
  const d = q.data;
  const total = d?.totals.reduce((s, t) => s + t.up + t.down, 0) ?? 0;
  const totalDown = d?.totals.reduce((s, t) => s + t.down, 0) ?? 0;
  const totalUp = d?.totals.reduce((s, t) => s + t.up, 0) ?? 0;

  return (
    <>
      <PageHeader
        title="流量统计"
        description="按容器、节点或出站查看历史流量"
        actions={
          <>
            <ToggleGroup type="single" variant="outline" size="sm" value={groupBy} onValueChange={(v) => v && setGroupBy(v as TrafficGroupBy)}>
              {DIMS.map((x) => <ToggleGroupItem key={x.v} value={x.v} className="px-3">{x.label}</ToggleGroupItem>)}
            </ToggleGroup>
            <ToggleGroup type="single" variant="outline" size="sm" value={range} onValueChange={(v) => v && setRange(v as TrafficRange)}>
              {RANGES.map((x) => <ToggleGroupItem key={x.v} value={x.v} className="px-2.5 text-xs">{x.label}</ToggleGroupItem>)}
            </ToggleGroup>
          </>
        }
      />
      {q.error ? (
        <ErrorState error={q.error} onRetry={() => void q.refetch()} />
      ) : (
        <>
          <div className="mb-8 grid gap-5 sm:grid-cols-3">
            <StatCard label="总流量" value={d ? formatBytes(total) : "—"} />
            <StatCard label="下载" value={d ? <span className="text-chart-down">{formatBytes(totalDown)}</span> : "—"} />
            <StatCard label="上传" value={d ? <span className="text-chart-up">{formatBytes(totalUp)}</span> : "—"} />
          </div>
          <Section title={`按${DIMS.find((x) => x.v === groupBy)?.label}堆叠（下载）`}>
            {!d ? (
              <Skeleton className="h-80" />
            ) : d.buckets.length === 0 ? (
              <EmptyState icon={BarChart3} title="暂无流量数据" />
            ) : (
              <div className="h-80">
                <ResponsiveContainer width="100%" height="100%">
                  <AreaChart data={d.buckets} margin={{ top: 8, right: 8, left: 0, bottom: 0 }}>
                    <CartesianGrid vertical={false} stroke="var(--border)" strokeDasharray="3 3" />
                    <XAxis dataKey="t" tickFormatter={(t: string) => tickLabel(t, range)} tick={{ fill: "var(--muted-foreground)", fontSize: 11 }} tickLine={false} axisLine={false} minTickGap={24} />
                    <YAxis tickFormatter={(v: number) => formatBytes(v, 0)} width={64} tick={{ fill: "var(--muted-foreground)", fontSize: 11 }} tickLine={false} axisLine={false} />
                    <Tooltip
                      contentStyle={{ background: "var(--popover)", border: "1px solid var(--border)", borderRadius: 8, fontSize: 12 }}
                      labelFormatter={(t) => new Date(String(t)).toLocaleString("zh-CN")}
                      formatter={(v) => formatBytes(Number(v))}
                    />
                    <Legend wrapperStyle={{ fontSize: 12 }} />
                    {d.keys.map((k, i) => (
                      <Area key={k} type="monotone" dataKey={k} stackId="1" stroke={COLORS[i % COLORS.length]} fill={COLORS[i % COLORS.length]} fillOpacity={0.35} isAnimationActive={false} />
                    ))}
                  </AreaChart>
                </ResponsiveContainer>
              </div>
            )}
          </Section>
          <Section title="排行" className="mt-3">
            {!d ? (
              <Skeleton className="h-48" />
            ) : (
              <Table className="text-sm">
                <TableHeader>
                  <TableRow>
                    <TableHead className="w-10">#</TableHead>
                    <TableHead>{DIMS.find((x) => x.v === groupBy)?.label}</TableHead>
                    <TableHead className="text-right">下载</TableHead>
                    <TableHead className="text-right">上传</TableHead>
                    <TableHead className="w-1/4">占比</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {[...d.totals].sort((a, b) => b.down + b.up - (a.down + a.up)).map((t, i) => {
                    const ratio = total ? (t.up + t.down) / total : 0;
                    return (
                      <TableRow key={t.key}>
                        <TableCell className="font-mono text-muted-foreground">{i + 1}</TableCell>
                        <TableCell className="font-medium">{t.key}</TableCell>
                        <TableCell className="text-right"><ByteText bytes={t.down} /></TableCell>
                        <TableCell className="text-right"><ByteText bytes={t.up} className="text-muted-foreground" /></TableCell>
                        <TableCell>
                          <div className="flex items-center gap-2">
                            <div className="h-1.5 flex-1 overflow-hidden rounded-full bg-muted">
                              <div className="h-full rounded-full" style={{ width: `${ratio * 100}%`, background: COLORS[d.keys.indexOf(t.key) % COLORS.length] }} />
                            </div>
                            <span className="w-12 text-right font-mono text-xs text-muted-foreground">{formatPercent(ratio)}</span>
                          </div>
                        </TableCell>
                      </TableRow>
                    );
                  })}
                </TableBody>
              </Table>
            )}
          </Section>
        </>
      )}
    </>
  );
}
