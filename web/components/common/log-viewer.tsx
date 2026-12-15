"use client";

import { Fragment, useRef, useState } from "react";
import { useVirtualizer } from "@tanstack/react-virtual";
import { Check, Copy } from "lucide-react";
import { toast } from "sonner";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import type { LogLine } from "@/schemas/monitor";
import { cn, formatClock, formatDateTime } from "@/lib/utils";

const LEVEL_CLS: Record<LogLine["level"], string> = {
  debug: "text-muted-foreground",
  info: "text-primary",
  warn: "text-warning",
  error: "text-destructive",
};

export const SOURCE_META: Record<string, { label: string; cls: string }> = {
  "sing-box": { label: "sing-box", cls: "text-violet-600 dark:text-violet-400" },
  core: { label: "core", cls: "text-sky-600 dark:text-sky-400" },
  access: { label: "access", cls: "text-emerald-600 dark:text-emerald-400" },
  gateway: { label: "gateway", cls: "text-amber-600 dark:text-amber-400" },
  dns: { label: "dns", cls: "text-cyan-600 dark:text-cyan-400" },
};

const ACCESS_RE = /^(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS)\s+(\S+)\s+(\d{3})\s+(.*)$/;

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

function renderMessage(line: LogLine, keyword: string) {
  if (line.source === "access") {
    const m = ACCESS_RE.exec(line.message);
    if (m) {
      const [, method, path, codeStr, rest] = m;
      const code = Number(codeStr);
      const codeCls =
        code >= 500
          ? "text-destructive font-semibold"
          : code >= 400
            ? "text-warning font-semibold"
            : code === 101
              ? "text-sky-600 dark:text-sky-400 font-semibold"
              : "text-emerald-600 dark:text-emerald-400";
      return (
        <span className="inline-flex min-w-0 items-center gap-2 truncate">
          <span className="w-12 shrink-0 font-semibold text-foreground/90">{highlight(method, keyword)}</span>
          <span className={cn("w-8 shrink-0 tabular-nums", codeCls)}>{highlight(codeStr, keyword)}</span>
          <span className="truncate text-foreground">{highlight(path, keyword)}</span>
          <span className="shrink-0 text-muted-foreground">{highlight(rest, keyword)}</span>
        </span>
      );
    }
  }
  return <span className="min-w-0 truncate">{highlight(line.message, keyword)}</span>;
}

/** 等宽日志查看器：级别/来源着色 + 访问日志结构高亮 + 关键词高亮 + 虚拟滚动 + 点击查看详情 */
export function LogViewer({
  lines,
  keyword = "",
  height = "calc(100svh - 330px)",
  emptyText = "等待日志…",
  className,
}: {
  lines: LogLine[];
  keyword?: string;
  height?: string;
  emptyText?: string;
  className?: string;
}) {
  const ref = useRef<HTMLDivElement>(null);
  const [selected, setSelected] = useState<LogLine | null>(null);
  const [copied, setCopied] = useState(false);
  const v = useVirtualizer({
    count: lines.length,
    getScrollElement: () => ref.current,
    estimateSize: () => 24,
    overscan: 20,
  });

  const copyLine = async (l: LogLine) => {
    const text = `${new Date(l.time).toISOString()} ${l.level.toUpperCase()} [${l.source}] ${l.message}`;
    try {
      await navigator.clipboard.writeText(text);
      setCopied(true);
      toast.success("已复制日志内容");
      setTimeout(() => setCopied(false), 1500);
    } catch {
      toast.error("复制失败");
    }
  };

  return (
    <>
      <div
        ref={ref}
        className={cn("overflow-auto rounded-xl border bg-card font-mono text-[12.5px] leading-[24px]", className)}
        style={{ height }}
      >
        {lines.length === 0 ? (
          <p className="p-8 text-center font-sans text-sm text-muted-foreground">{emptyText}</p>
        ) : (
          <div className="relative min-w-[780px]" style={{ height: v.getTotalSize() }}>
            {v.getVirtualItems().map((vi) => {
              const l = lines[vi.index];
              const sm = SOURCE_META[l.source] ?? { label: l.source, cls: "text-muted-foreground" };
              return (
                <button
                  type="button"
                  key={l.id}
                  onClick={() => setSelected(l)}
                  className={cn(
                    "absolute inset-x-0 flex w-full cursor-pointer items-center gap-3 px-3 text-left whitespace-pre transition-colors hover:bg-accent/50",
                    l.level === "error" && "bg-destructive/5",
                    l.level === "warn" && "bg-warning/5",
                  )}
                  style={{ height: vi.size, transform: `translateY(${vi.start}px)` }}
                >
                  <span className="shrink-0 text-muted-foreground tabular-nums">{formatClock(l.time, true)}</span>
                  <span className={cn("w-11 shrink-0 font-semibold uppercase", LEVEL_CLS[l.level])}>{l.level}</span>
                  <span className={cn("w-[68px] shrink-0 truncate", sm.cls)}>{sm.label}</span>
                  {renderMessage(l, keyword)}
                </button>
              );
            })}
          </div>
        )}
      </div>

      <Dialog open={!!selected} onOpenChange={(o) => !o && setSelected(null)}>
        <DialogContent className="sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2 text-base">
              日志详情
              {selected && (
                <>
                  <Badge variant="outline" className={cn("font-mono uppercase", LEVEL_CLS[selected.level])}>
                    {selected.level}
                  </Badge>
                  <Badge variant="secondary" className="font-mono">
                    {selected.source}
                  </Badge>
                </>
              )}
            </DialogTitle>
          </DialogHeader>
          {selected && (
            <div className="space-y-3">
              <div className="flex items-center justify-between text-xs text-muted-foreground">
                <span className="font-mono">{formatDateTime(selected.time)}</span>
                <Button size="xs" variant="outline" onClick={() => void copyLine(selected)}>
                  {copied ? <Check className="size-3.5" /> : <Copy className="size-3.5" />}
                  {copied ? "已复制" : "复制完整行"}
                </Button>
              </div>
              <pre className="max-h-96 overflow-auto rounded-lg border bg-muted/40 p-3 font-mono text-xs leading-relaxed break-all whitespace-pre-wrap">
                {selected.message}
              </pre>
            </div>
          )}
        </DialogContent>
      </Dialog>
    </>
  );
}
