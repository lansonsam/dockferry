"use client";

import { Loader2 } from "lucide-react";
import { cn } from "@/lib/utils";

/** 只给小圆点上色：< 150 绿 · 150–400 黄 · > 400 橙 · 超时 红 · 未测 灰 */
export function latencyDot(ms: number | null | undefined) {
  if (ms == null) return "bg-muted-foreground/40";
  if (ms < 0) return "bg-destructive";
  if (ms < 150) return "bg-success";
  if (ms < 400) return "bg-warning";
  return "bg-caution";
}

export function latencyLabel(ms: number | null | undefined) {
  if (ms == null) return "未测";
  if (ms < 0) return "超时";
  return `${ms} ms`;
}

export function LatencyPill({
  ms,
  loading,
  onTest,
  className,
}: {
  ms: number | null | undefined;
  loading?: boolean;
  onTest?: () => void;
  className?: string;
}) {
  const cls = cn(
    "inline-flex h-6 min-w-16 shrink-0 items-center justify-end gap-1.5 rounded-md px-1.5 font-mono text-xs whitespace-nowrap tabular-nums transition-colors",
    ms == null || ms < 0 ? "text-muted-foreground" : "text-foreground",
    onTest && "cursor-pointer hover:bg-muted",
    className,
  );
  const content = loading ? (
    <Loader2 className="size-3 animate-spin text-muted-foreground" />
  ) : (
    <>
      <span className={cn("size-1.5 shrink-0 rounded-full", latencyDot(ms))} />
      {latencyLabel(ms)}
    </>
  );
  if (!onTest) return <span className={cls}>{content}</span>;
  return (
    <button
      type="button"
      className={cls}
      title="点击重新测速"
      disabled={loading}
      onClick={(e) => {
        e.stopPropagation();
        onTest();
      }}
    >
      {content}
    </button>
  );
}
