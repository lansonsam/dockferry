"use client";

import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { AlertTriangle, FileDiff, Loader2, Undo2, Upload } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { configApi } from "@/lib/api/system";
import { ApiError } from "@/lib/api/client";
import { qk } from "@/lib/query-keys";
import { usePendingStore } from "@/stores/pending-store";
import { formatClock } from "@/lib/utils";
import { JsonDiffDialog } from "./json-diff-dialog";

const ACTION_LABEL = { create: "新增", update: "修改", delete: "删除", reorder: "排序" } as const;

/** 底部“改动待应用”条：查看差异 / 放弃 / 应用 */
export function PendingChangesBar() {
  const qc = useQueryClient();
  const { data } = useQuery({ queryKey: qk.config.pending(), queryFn: configApi.pending, refetchInterval: 15_000 });
  const { changes, setChanges, diffOpen, setDiffOpen, lastError, setLastError } = usePendingStore();
  const [discardOpen, setDiscardOpen] = useState(false);

  useEffect(() => {
    if (data) setChanges(data.changes);
  }, [data, setChanges]);

  const apply = useMutation({
    mutationFn: configApi.apply,
    onSuccess: (r) => {
      setLastError(null);
      setDiffOpen(false);
      toast.success("配置已应用", { description: `sing-box check 通过 · 已生成快照 · 热重载 ${r.durationMs}ms` });
      void qc.invalidateQueries();
    },
    onError: (e) => {
      const detail = e instanceof ApiError && e.code === "CONFIG_CHECK_FAILED" ? e.message : null;
      setLastError(detail ?? e.message);
      toast.error("应用失败", { description: e.message });
    },
  });
  const discard = useMutation({
    mutationFn: configApi.discard,
    onSuccess: () => {
      setLastError(null);
      toast.success("已放弃所有未应用的改动");
      void qc.invalidateQueries();
    },
    onError: (e) => toast.error(e.message),
  });

  const count = changes.length;
  if (count === 0 && !diffOpen) return null;

  return (
    <>
      {count > 0 && (
        <div className="sticky bottom-0 z-30 border-t bg-background/95 backdrop-blur">
          {lastError && (
            <div className="flex items-start gap-2 border-b px-4 py-2 font-mono text-xs text-muted-foreground">
              <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-destructive" />
              <span className="break-all">{lastError}</span>
            </div>
          )}
          <div className="mx-auto flex max-w-[1440px] flex-wrap items-center gap-2 px-4 py-2.5 md:px-6">
            <AlertTriangle className="size-4 text-warning" />
            <span className="text-sm">
              <span className="font-semibold tabular-nums">{count}</span> 项改动待应用
            </span>
            <span className="hidden truncate text-xs text-muted-foreground lg:inline lg:max-w-md">
              最近：{changes[changes.length - 1]?.summary}
            </span>
            <div className="ml-auto flex items-center gap-2">
              <Button variant="outline" size="sm" onClick={() => setDiffOpen(true)}>
                <FileDiff /> <span className="hidden sm:inline">查看差异</span>
              </Button>
              <Button variant="ghost" size="sm" onClick={() => setDiscardOpen(true)} disabled={discard.isPending}>
                <Undo2 /> <span className="hidden sm:inline">放弃</span>
              </Button>
              <Button size="sm" onClick={() => apply.mutate()} disabled={apply.isPending}>
                {apply.isPending ? <Loader2 className="animate-spin" /> : <Upload />} 应用
              </Button>
            </div>
          </div>
        </div>
      )}
      <ConfirmDialog
        open={discardOpen}
        onOpenChange={setDiscardOpen}
        title={`放弃 ${count} 项改动？`}
        description="草稿会恢复到当前正在运行的配置，此操作无法撤销。"
        confirmLabel="放弃改动"
        onConfirm={() => discard.mutateAsync()}
      />
      <JsonDiffDialog
        open={diffOpen}
        onOpenChange={setDiffOpen}
        title={`待应用改动（${count}）`}
        before={data?.before ?? ""}
        after={data?.after ?? ""}
        footer={
          <div className="flex justify-end gap-2">
            <Button variant="outline" onClick={() => setDiffOpen(false)}>
              关闭
            </Button>
            <Button onClick={() => apply.mutate()} disabled={apply.isPending || count === 0}>
              {apply.isPending ? <Loader2 className="animate-spin" /> : <Upload />} 校验并应用
            </Button>
          </div>
        }
      >
        <div className="max-h-32 space-y-1 overflow-auto rounded-lg border bg-muted/30 p-2">
          {changes.length === 0 && <p className="text-xs text-muted-foreground">没有待应用的改动</p>}
          {changes.map((c) => (
            <div key={c.id} className="flex items-center gap-2 text-xs">
              <span className="font-mono text-muted-foreground">{formatClock(c.at)}</span>
              <Badge variant={c.action === "delete" ? "destructive" : "secondary"}>{ACTION_LABEL[c.action]}</Badge>
              <span className="text-muted-foreground">{c.resource}</span>
              <span className="truncate">{c.summary}</span>
            </div>
          ))}
        </div>
      </JsonDiffDialog>
    </>
  );
}
