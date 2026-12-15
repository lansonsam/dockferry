"use client";

import { useMemo, useState } from "react";
import { usePathname, useRouter, useSearchParams } from "next/navigation";
import { useMutation, useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import { Archive, CheckCircle2, Copy, Download, FileCode2, FileDiff, Loader2, Save, ShieldCheck, Sliders, XCircle } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Switch } from "@/components/ui/switch";
import { Badge } from "@/components/ui/badge";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { PageHeader, Section } from "@/components/common/page-header";
import { SwitchRow } from "@/components/common/field";
import { CodeEditor } from "@/components/common/code-editor";
import { ErrorState } from "@/components/common/empty-state";
import { useDraftMutation } from "@/hooks/use-api";
import { configApi } from "@/lib/api/system";
import { qk } from "@/lib/query-keys";
import { usePendingStore } from "@/stores/pending-store";
import type { Override } from "@/schemas/system";
import { downloadText, formatDateTime } from "@/lib/utils";
import { BackupPage } from "./backup-page";

function CheckLine({ ok, output }: { ok: boolean; output: string }) {
  return (
    <div className={`flex items-start gap-2 rounded-md border px-3 py-2 font-mono text-xs text-muted-foreground`}>
      {ok ? <CheckCircle2 className="mt-px size-3.5 shrink-0 text-success" /> : <XCircle className="mt-px size-3.5 shrink-0 text-destructive" />}
      <span className="break-all">{output}</span>
    </div>
  );
}

function OverrideEditor() {
  const { data, dataUpdatedAt } = useQuery({ queryKey: qk.config.override(), queryFn: configApi.getOverride });
  if (!data) return <Skeleton className="h-80" />;
  return <OverrideEditorInner key={dataUpdatedAt} initial={data} />;
}

function OverrideEditorInner({ initial }: { initial: Override }) {
  const [json, setJson] = useState(initial.json);
  const [enabled, setEnabled] = useState(initial.enabled);
  const parseError = useMemo(() => {
    try {
      JSON.parse(json || "{}");
      return null;
    } catch (e) {
      return (e as Error).message;
    }
  }, [json]);
  const save = useDraftMutation(() => configApi.setOverride({ enabled, json }), { invalidate: [qk.config.override()], success: "覆盖片段已保存为草稿" });
  return (
    <Section
      title="高级模式：手写覆盖片段"
      description="以 JSON merge 方式合并到生成的配置上（对象深度合并，数组整体替换）。应用前可在底部「查看差异」确认。"
      actions={
        <Button size="sm" onClick={() => save.mutate(undefined)} disabled={!!parseError || save.isPending}>
          {save.isPending ? <Loader2 className="animate-spin" /> : <Save />} 保存为草稿
        </Button>
      }
    >
      <SwitchRow title="启用覆盖" description="关闭时片段保留但不生效">
        <Switch checked={enabled} onCheckedChange={setEnabled} />
      </SwitchRow>
      <div className="mt-2">
        <CodeEditor value={json} onChange={setJson} height={320} />
      </div>
      {parseError && <p className="mt-2 font-mono text-xs text-destructive">JSON 解析错误：{parseError}</p>}
    </Section>
  );
}

export function ConfigPage() {
  const params = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  const rawTab = params.get("tab");
  const tab = rawTab === "override" ? "override" : rawTab === "backup" ? "backup" : "current";
  const setTab = (next: string) => {
    const sp = new URLSearchParams(params.toString());
    if (next === "override" || next === "backup") sp.set("tab", next);
    else sp.delete("tab");
    const qs = sp.toString();
    router.replace(qs ? `${pathname}?${qs}` : pathname, { scroll: false });
  };

  const current = useQuery({ queryKey: qk.config.current(), queryFn: configApi.current });
  const setDiffOpen = usePendingStore((s) => s.setDiffOpen);
  const pendingCount = usePendingStore((s) => s.changes.length);
  const [checkResult, setCheckResult] = useState<{ ok: boolean; output: string } | null>(null);
  const check = useMutation({
    mutationFn: async () => {
      const p = await configApi.pending();
      return configApi.check(p.after);
    },
    onSuccess: (r) => {
      setCheckResult(r);
      if (r.ok) toast.success("草稿配置校验通过");
      else toast.error("草稿配置校验失败");
    },
    onError: (e) => toast.error(e.message),
  });

  if (tab !== "backup" && current.error) return <ErrorState error={current.error} onRetry={() => void current.refetch()} />;
  return (
    <>
      <PageHeader
        title="配置与备份"
        description={
          tab === "backup"
            ? "导出整套配置用于迁移，或从应用快照快速回滚"
            : current.data
              ? `生成于 ${formatDateTime(current.data.generatedAt)}`
              : undefined
        }
        actions={
          tab !== "backup" ? (
            <>
              <Button variant="outline" size="sm" onClick={() => check.mutate()} disabled={check.isPending}>
                {check.isPending ? <Loader2 className="animate-spin" /> : <ShieldCheck />} 校验草稿（sing-box check）
              </Button>
              <Button variant="outline" size="sm" onClick={() => setDiffOpen(true)}>
                <FileDiff /> 草稿差异 {pendingCount > 0 && <Badge className="ml-1 h-4 px-1.5">{pendingCount}</Badge>}
              </Button>
            </>
          ) : undefined
        }
      />
      <Tabs value={tab} onValueChange={setTab}>
        <TabsList>
          <TabsTrigger value="current" className="gap-1.5 px-3.5">
            <FileCode2 className="size-3.5" /> 当前配置
          </TabsTrigger>
          <TabsTrigger value="override" className="gap-1.5 px-3.5">
            <Sliders className="size-3.5" /> 高级覆盖
          </TabsTrigger>
          <TabsTrigger value="backup" className="gap-1.5 px-3.5">
            <Archive className="size-3.5" /> 备份与快照
          </TabsTrigger>
        </TabsList>
        <TabsContent value="current" className="mt-4 space-y-3">
          {current.data && <CheckLine {...current.data.check} />}
          {checkResult && <CheckLine {...checkResult} />}
          <div className="flex gap-2">
            <Button
              size="sm"
              variant="outline"
              disabled={!current.data}
              onClick={() => {
                void navigator.clipboard.writeText(current.data?.json ?? "");
                toast.success("已复制");
              }}
            >
              <Copy /> 复制
            </Button>
            <Button size="sm" variant="outline" disabled={!current.data} onClick={() => downloadText("config.json", current.data?.json ?? "")}>
              <Download /> 下载
            </Button>
          </div>
          {current.data ? <CodeEditor value={current.data.json} readOnly height="calc(100svh - 330px)" /> : <Skeleton className="h-[500px]" />}
          <p className="text-xs text-muted-foreground">敏感字段（密码、私钥）在面板中显示为 ******，实际配置由 dockferry-core 生成。</p>
        </TabsContent>
        <TabsContent value="override" className="mt-4">
          <OverrideEditor />
        </TabsContent>
        <TabsContent value="backup" className="mt-4">
          <BackupPage embedded />
        </TabsContent>
      </Tabs>
    </>
  );
}
