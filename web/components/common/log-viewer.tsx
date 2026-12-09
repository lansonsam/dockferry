"use client";

import { Fragment, useRef } from "react";
import { useVirtualizer } from "@tanstack/react-virtual";
import type { LogLine } from "@/schemas/monitor";
import { cn, formatClock } from "@/lib/utils";

const LEVEL_CLS: Record<LogLine["level"], string> = {
  debug: "text-muted-foreground",
  info: "text-primary",
  warn: "text-warning",
  error: "text-destructive",
};

function highlight(text: string, kw: string) {
  if (!kw) return text;
  const parts = text.split(new RegExp(`(${kw.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")})`, "gi"));
  return parts.map((p, i) =>
    i % 2 === 1 ? (
      <mark key={i} className="rounded-sm bg-foreground/15 px-0.5 font-semibold text-foreground">
        {p}
      </mark>
    ) : (
      <Fragment key={i}>{p}</Fragment>
    ),
  );
}

/** 等宽日志查看器：级别着色 + 关键词高亮 + 虚拟滚动 */
export function LogViewer({
  lines,
  keyword = "",
  height = "calc(100svh - 280px)",
  className,
}: {
  lines: LogLine[];
  keyword?: string;
  height?: string;
  className?: string;
}) {
  const ref = useRef<HTMLDivElement>(null);
  const v = useVirtualizer({ count: lines.length, getScrollElement: () => ref.current, estimateSize: () => 22, overscan: 20 });
  return (
    <div ref={ref} className={cn("overflow-auto rounded-xl border bg-card font-mono text-[12.5px] leading-[22px]", className)} style={{ height }}>
      {lines.length === 0 ? (
        <p className="p-6 text-center font-sans text-sm text-muted-foreground">等待日志…</p>
      ) : (
        <div className="relative min-w-[760px]" style={{ height: v.getTotalSize() }}>
          {v.getVirtualItems().map((vi) => {
            const l = lines[vi.index];
            return (
              <div
                key={l.id}
                className={cn("absolute inset-x-0 flex gap-3 px-3 whitespace-pre hover:bg-accent/40")}
                style={{ height: vi.size, transform: `translateY(${vi.start}px)` }}
              >
                <span className="shrink-0 text-muted-foreground tabular-nums">{formatClock(l.time, true)}</span>
                <span className={cn("w-11 shrink-0 font-semibold uppercase", LEVEL_CLS[l.level])}>{l.level}</span>
                <span className={cn("w-16 shrink-0", l.source === "core" ? "text-chart-down" : "text-chart-up")}>{l.source}</span>
                <span className="min-w-0 truncate">{highlight(l.message, keyword)}</span>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
