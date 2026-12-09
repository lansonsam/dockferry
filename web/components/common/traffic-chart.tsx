"use client";

import { Area, AreaChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import { formatClock, formatSpeed, formatBytes } from "@/lib/utils";

type Point = { t: number | string; up: number; down: number };

function ChartTooltip({ active, payload, label, unit }: { active?: boolean; payload?: { dataKey?: unknown; value?: unknown }[]; label?: unknown; unit: "speed" | "bytes" }) {
  if (!active || !payload?.length) return null;
  const fmt = unit === "speed" ? formatSpeed : formatBytes;
  return (
    <div className="rounded-lg border bg-popover px-3 py-2 text-xs shadow-md">
      <div className="mb-1 font-mono text-muted-foreground">{typeof label === "number" ? formatClock(label) : new Date(String(label)).toLocaleString("zh-CN")}</div>
      {payload.map((p) => (
        <div key={String(p.dataKey)} className="flex items-center gap-2">
          <span className={p.dataKey === "up" ? "w-3 border-t-2 border-dashed border-chart-up" : "w-3 border-t-2 border-chart-down"} />
          <span>{p.dataKey === "up" ? "上传" : "下载"}</span>
          <span className="ml-auto font-mono tabular-nums">{fmt(Number(p.value))}</span>
        </div>
      ))}
    </div>
  );
}

/** 上传 / 下载双曲线（实时速率或历史流量） */
export function TrafficChart({
  data,
  height = 220,
  unit = "speed",
  compact,
}: {
  data: Point[];
  height?: number;
  unit?: "speed" | "bytes";
  compact?: boolean;
}) {
  const fmt = unit === "speed" ? formatSpeed : formatBytes;
  return (
    <div style={{ height }} className="w-full">
      <ResponsiveContainer width="100%" height="100%">
        <AreaChart data={data} margin={{ top: 6, right: 4, bottom: 0, left: 0 }}>
          <defs>
            <linearGradient id="g-up" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0%" stopColor="var(--chart-up)" stopOpacity={0.12} />
              <stop offset="100%" stopColor="var(--chart-up)" stopOpacity={0} />
            </linearGradient>
            <linearGradient id="g-down" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0%" stopColor="var(--chart-down)" stopOpacity={0.18} />
              <stop offset="100%" stopColor="var(--chart-down)" stopOpacity={0} />
            </linearGradient>
          </defs>
          {!compact && <CartesianGrid vertical={false} stroke="var(--border)" strokeDasharray="3 3" />}
          <XAxis
            dataKey="t"
            hide={compact}
            tickFormatter={(v: number | string) => (typeof v === "number" ? formatClock(v) : new Date(v).getHours() + ":00")}
            tick={{ fill: "var(--muted-foreground)", fontSize: 11 }}
            tickLine={false}
            axisLine={false}
            minTickGap={40}
          />
          <YAxis
            hide={compact}
            width={72}
            tickFormatter={(v: number) => fmt(v)}
            tick={{ fill: "var(--muted-foreground)", fontSize: 11 }}
            tickLine={false}
            axisLine={false}
          />
          <Tooltip content={<ChartTooltip unit={unit} />} cursor={{ stroke: "var(--border)" }} />
          <Area type="monotone" dataKey="down" stroke="var(--chart-down)" fill="url(#g-down)" strokeWidth={1.8} isAnimationActive={false} />
          {/* 上传：中灰虚线（用明度和线型区分，不用彩色） */}
          <Area type="monotone" dataKey="up" stroke="var(--chart-up)" strokeDasharray="5 4" fill="url(#g-up)" strokeWidth={1.6} isAnimationActive={false} />
        </AreaChart>
      </ResponsiveContainer>
    </div>
  );
}
