"use client";

import { useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Archive, Camera, Download, FileDiff, History, Loader2, Trash2, Upload } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { PageHeader, Section } from "@/components/common/page-header";
import { Mono } from "@/components/common/format";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { EmptyState, QueryState } from "@/components/common/empty-state";
import { JsonDiffDialog } from "@/components/layout/json-diff-dialog";
import { useActionMutation, useDraftMutation } from "@/hooks/use-api";
import { snapshotsApi } from "@/lib/api/system";
import { qk } from "@/lib/query-keys";
import type { Snapshot } from "@/schemas/system";
import { downloadText, formatBytes, formatDateTime, formatRelative } from "@/lib/utils";

export function BackupPage({ embedded }: { embedded?: boolean } = {}) {
  const qc = useQueryClient();
  const snaps = useQuery({ queryKey: qk.snapshots.list(), queryFn: snapshotsApi.list });
  const [reason, setReason] = useState("");
  const [diff, setDiff] = useState<{ snap: Snapshot; before: string; after: string } | null>(null);
  const [restoring, setRestoring] = useState<Snapshot | null>(null);
  const fileRef = useRef<HTMLInputElement>(null);

  const create = useActionMutation((r: string) => snapshotsApi.create(r), { invalidate: [qk.snapshots.list()], success: "已创建快照", onSuccess: () => setReason("") });
  const remove = useActionMutation((s: Snapshot) => snapshotsApi.remove(s.id), { invalidate: [qk.snapshots.list()], success: "快照已删除" });
  const restore = useMutation({
    mutationFn: (s: Snapshot) => snapshotsApi.restore(s.id),
    onSuccess: (_, s) => {
      toast.success(`已回滚到 ${formatDateTime(s.createdAt)} 的快照`, { description: "配置已重新生成并热重载" });
      void qc.invalidateQueries();
    },
    onError: (e) => toast.error(e.message),
  });
  const openDiff = useMutation({
    mutationFn: async (s: Snapshot) => ({ snap: s, ...(await snapshotsApi.diff(s.id)) }),
    onSuccess: setDiff,
    onError: (e) => toast.error(e.message),
  });
  const exportAll = useMutation({
    mutationFn: snapshotsApi.exportAll,
    onSuccess: (data) => downloadText(`dockferry-backup-${new Date().toISOString().slice(0, 10)}.json`, JSON.stringify(data, null, 2)),
    onError: (e) => toast.error(e.message),
  });
  const importAll = useDraftMutation((data: unknown) => snapshotsApi.importAll(data), {
    invalidate: [[]],
    success: "备份已导入为草稿，确认差异后点击「应用」",
    onSuccess: (r) => r.warnings.forEach((w) => toast.warning(w, { duration: 10_000 })),
  });

  const onFile = async (f: File | undefined) => {
    if (!f) return;
    try {
      importAll.mutate(JSON.parse(await f.text()));
    } catch {
      toast.error("文件不是合法的 JSON");
    } finally {
      if (fileRef.current) fileRef.current.value = "";
    }
  };

  return (
    <>
      {!embedded && <PageHeader title="备份与恢复" description="每次应用前自动快照，可对比和回滚" />}
      <div className="mb-4 grid gap-5 lg:grid-cols-2">
        <Section title="导出 / 导入">
          <div className="flex flex-wrap gap-2">
            <Button variant="outline" onClick={() => exportAll.mutate()} disabled={exportAll.isPending}>
              {exportAll.isPending ? <Loader2 className="animate-spin" /> : <Download />} 导出 JSON
            </Button>
            <Button variant="outline" onClick={() => fileRef.current?.click()} disabled={importAll.isPending}>
              {importAll.isPending ? <Loader2 className="animate-spin" /> : <Upload />} 导入 JSON
            </Button>
            <input ref={fileRef} type="file" accept="application/json,.json" className="hidden" onChange={(e) => void onFile(e.target.files?.[0])} />
          </div>
          <p className="mt-2 text-xs text-muted-foreground">导入的内容会先进入草稿，不会直接生效。</p>
          <p className="mt-1 text-xs text-muted-foreground">导出文件不含节点密钥、订阅地址、配置覆盖、管理员密码和 Token；导入时空的密钥会保留本机已有的值。</p>
        </Section>
        <Section title="手动快照">
          <form className="flex gap-2" onSubmit={(e) => (e.preventDefault(), create.mutate(reason || "手动快照"))}>
            <Input value={reason} onChange={(e) => setReason(e.target.value)} placeholder="备注（可选）" />
            <Button type="submit" disabled={create.isPending}>{create.isPending ? <Loader2 className="animate-spin" /> : <Camera />} 创建</Button>
          </form>
        </Section>
      </div>
      <QueryState query={snaps} empty={<EmptyState icon={Archive} title="还没有快照" description="第一次应用配置时会自动生成" />}>
        {(list) => (
          <div className="overflow-hidden rounded-xl border bg-card">
            <Table className="text-sm">
              <TableHeader>
                <TableRow>
                  <TableHead>时间</TableHead>
                  <TableHead>说明</TableHead>
                  <TableHead className="hidden sm:table-cell">大小</TableHead>
                  <TableHead className="w-56 text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {list.map((s, i) => (
                  <TableRow key={s.id}>
                    <TableCell>
                      <Mono>{formatDateTime(s.createdAt)}</Mono>
                      <div className="text-xs text-muted-foreground">{formatRelative(s.createdAt)}</div>
                    </TableCell>
                    <TableCell>
                      <div className="flex items-center gap-2">
                        {s.reason}
                        {i === 0 && <Badge variant="secondary">最新</Badge>}
                        {!s.auto && <Badge variant="outline">手动</Badge>}
                      </div>
                    </TableCell>
                    <TableCell className="hidden sm:table-cell"><Mono className="text-muted-foreground">{formatBytes(s.sizeBytes)}</Mono></TableCell>
                    <TableCell className="text-right">
                      <Button size="xs" variant="ghost" onClick={() => openDiff.mutate(s)} disabled={openDiff.isPending}><FileDiff /> 对比</Button>
                      <Button size="xs" variant="ghost" onClick={() => setRestoring(s)}><History /> 回滚</Button>
                      <Button size="icon-xs" variant="ghost" className="text-muted-foreground hover:text-destructive" aria-label="删除" onClick={() => remove.mutate(s)}><Trash2 /></Button>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        )}
      </QueryState>
      <JsonDiffDialog
        open={!!diff}
        onOpenChange={(v) => !v && setDiff(null)}
        title="快照对比"
        description={diff ? `左：${formatDateTime(diff.snap.createdAt)} 的快照 · 右：当前运行的配置` : undefined}
        before={diff?.before ?? ""}
        after={diff?.after ?? ""}
      />
      <ConfirmDialog
        open={!!restoring}
        onOpenChange={(v) => !v && setRestoring(null)}
        title="回滚到这个快照？"
        description={<>当前配置和所有未应用的草稿都会被替换为 <Mono>{restoring && formatDateTime(restoring.createdAt)}</Mono> 的版本，并立即热重载。</>}
        confirmText="回滚"
        confirmLabel="确认回滚"
        onConfirm={() => restoring && restore.mutateAsync(restoring)}
      />
    </>
  );
}
