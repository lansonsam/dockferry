"use client";

import Link from "next/link";
import { useQuery } from "@tanstack/react-query";
import { ArrowUpCircle, Database, Loader2, RotateCw, Wand2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Skeleton } from "@/components/ui/skeleton";
import { PageHeader, Section, StatCard } from "@/components/common/page-header";
import { Mono } from "@/components/common/format";
import { StatusBadge } from "@/components/common/status-badge";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { ErrorState } from "@/components/common/empty-state";
import { useActionMutation } from "@/hooks/use-api";
import { coreApi } from "@/lib/api/system";
import { qk } from "@/lib/query-keys";
import { formatBytes, formatDateTime, formatDuration, formatRelative } from "@/lib/utils";
import type { Backend, SingBox } from "@/schemas/system";

const DB_LABEL: Record<string, string> = { sqlite: "SQLite", postgres: "PostgreSQL" };

export function CorePage({ embedded }: { embedded?: boolean } = {}) {
  const core = useQuery({ queryKey: qk.core(), queryFn: coreApi.get, refetchInterval: 5000 });
  const inv = [qk.core(), qk.overview()];
  // 重启后代理出口可能变了（selector 回落默认成员），顶栏出口跟着刷新
  const restart = useActionMutation(() => coreApi.restart(), { invalidate: [...inv, qk.egress()], success: "sing-box 已重启" });

  if (core.error) return <ErrorState error={core.error} onRetry={() => void core.refetch()} />;
  const c = core.data;
  const history = c
    ? [...c.backend.history, ...(c.singbox?.history ?? [])].sort((a, b) => Date.parse(b.at) - Date.parse(a.at))
    : [];
  const restartBtn = c?.singbox && (
    <ConfirmDialog
      trigger={<Button variant="destructive" size="sm" disabled={restart.isPending}>{restart.isPending ? <Loader2 className="animate-spin" /> : <RotateCw />} 重启 sing-box</Button>}
      title="重启 sing-box？"
      description="所有连接会中断 1–2 秒，容器的长连接需要重新建立。"
      confirmText="sing-box"
      confirmLabel="重启"
      onConfirm={() => restart.mutateAsync(undefined)}
    />
  );

  return (
    <>
      {!embedded ? (
        <PageHeader
          title="内核管理"
          description="DockFerry 后端与 sing-box 代理内核的版本和运行状态"
          actions={restartBtn}
        />
      ) : (
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <p className="text-sm text-muted-foreground">DockFerry 后端与 sing-box 代理内核的版本、数据库和运行状态</p>
          {restartBtn}
        </div>
      )}
      {!c ? (
        <Skeleton className="h-60" />
      ) : (
        <div className="space-y-8">
          <BackendPanel b={c.backend} />
          {c.singbox ? <SingBoxPanel s={c.singbox} /> : <SingBoxMissing />}
          <div className="grid gap-5 lg:grid-cols-2">
            <Section title="初始化向导">
              <div className="flex items-center gap-4">
                <p className="flex-1 text-muted-foreground">重新检查环境、创建网络、套用 DNS 预设。</p>
                <Button variant="outline" asChild>
                  <Link href="/setup?rerun=1"><Wand2 /> 重新运行</Link>
                </Button>
              </div>
            </Section>
            <Section title="事件记录">
              {history.length === 0 ? (
                <p className="text-sm text-muted-foreground">暂无事件</p>
              ) : (
                <ul className="max-h-64 space-y-1.5 overflow-y-auto">
                  {history.map((h, i) => (
                    <li key={i} className="flex gap-3 text-sm">
                      <Mono className="shrink-0 text-muted-foreground">{formatDateTime(h.at)}</Mono>
                      <span className="min-w-0 break-words">{h.event}</span>
                    </li>
                  ))}
                </ul>
              )}
            </Section>
          </div>
        </div>
      )}
    </>
  );
}

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex items-baseline gap-3 text-sm">
      <span className="w-20 shrink-0 text-muted-foreground">{label}</span>
      <span className="min-w-0 break-all">{children}</span>
    </div>
  );
}

function BackendPanel({ b }: { b: Backend }) {
  const d = b.database;
  return (
    <div>
      <h2 className="mb-4 font-semibold">DockFerry 后端</h2>
      <div className="mb-5 grid gap-5 sm:grid-cols-2 xl:grid-cols-4">
        <StatCard label="状态" value={<StatusBadge status="running" label="运行中" className="text-base [&>span:last-child]:text-foreground" />} hint={`PID ${b.pid}`} />
        <StatCard
          label="版本"
          value={<Mono>v{b.version}</Mono>}
          hint={<>构建 <Mono>{b.commitShort}</Mono>{b.dirty && <Badge variant="outline" className="ml-2">含未提交改动</Badge>}</>}
        />
        <StatCard label="运行时长" value={formatDuration(b.uptimeSec)} hint={`启动于 ${formatDateTime(b.startedAt)}`} />
        <StatCard label="内存 / Goroutines" value={formatBytes(b.memoryBytes)} hint={`${b.goroutines} goroutines`} />
      </div>
      <div className="grid gap-5 lg:grid-cols-2">
        <Section title="构建信息">
          <div className="space-y-2">
            <Field label="提交"><Mono>{b.commit}</Mono></Field>
            <Field label="提交时间">{b.commitTime ? formatDateTime(b.commitTime) : "—"}</Field>
            <Field label="构建时间">{b.buildTime ? formatDateTime(b.buildTime) : "—"}</Field>
            <Field label="运行环境"><Mono>{b.goVersion} {b.platform}</Mono></Field>
          </div>
        </Section>
        <Section title="数据库">
          <div className="space-y-2">
            <Field label="状态">
              {!d.ready ? (
                <StatusBadge status="error" label="未初始化" />
              ) : d.healthy ? (
                <StatusBadge status="running" label="已连接" />
              ) : (
                <StatusBadge status="error" label={`连接异常：${d.error || "未知原因"}`} />
              )}
            </Field>
            <Field label="类型">
              {d.driver ? `${DB_LABEL[d.driver] ?? d.driver}${d.serverVersion ? ` ${d.serverVersion}` : ""}` : "—"}
            </Field>
            <Field label="位置"><Mono>{d.description || "—"}</Mono></Field>
            <Field label="结构版本">
              {d.healthy ? <>v{d.schemaVersion}{d.schemaVersion < d.latestSchema && <Badge variant="outline" className="ml-2">待升级到 v{d.latestSchema}</Badge>}</> : "—"}
            </Field>
          </div>
        </Section>
      </div>
    </div>
  );
}

function SingBoxMissing() {
  return (
    <div>
      <h2 className="mb-4 font-semibold">sing-box 代理内核</h2>
      <Section>
        <div className="flex flex-wrap items-center gap-3">
          <Badge variant="secondary">未接入</Badge>
          <p className="text-muted-foreground">将在 M2 接入。接入后可以在这里查看运行状态、重启、升级和更新 Geo 数据库。</p>
        </div>
      </Section>
    </div>
  );
}

function SingBoxPanel({ s }: { s: SingBox }) {
  const inv = [qk.core(), qk.overview()];
  const upgrade = useActionMutation(() => coreApi.upgrade(), { invalidate: inv, success: (c) => `已升级到 ${c.singbox?.version ?? ""}` });
  const geo = useActionMutation(() => coreApi.geoUpdate(), {
    invalidate: [...inv, qk.rulesets.all],
    success: "Geo 规则集缓存已刷新",
  });
  const hasUpdate = s.latestVersion !== s.version;
  return (
    <div>
      <h2 className="mb-4 font-semibold">sing-box 代理内核</h2>
      <div className="mb-5 grid gap-5 sm:grid-cols-2 xl:grid-cols-4">
        <StatCard label="状态" value={<StatusBadge status={s.running ? "running" : "error"} label={s.running ? "运行中" : "已停止"} className="text-base [&>span:last-child]:text-foreground" />} hint={`PID ${s.pid ?? "—"}`} />
        <StatCard label="版本" value={<Mono>v{s.version}</Mono>} hint={<>通道 {s.channel === "stable" ? "稳定版" : "测试版"}</>} />
        <StatCard label="运行时长" value={formatDuration(s.uptimeSec)} />
        <StatCard label="内存 / Goroutines" value={formatBytes(s.memoryBytes)} hint={`${s.goroutines} goroutines`} />
      </div>
      <div className="grid gap-5 lg:grid-cols-2">
        <Section title="版本更新">
          <div className="flex flex-wrap items-center gap-3">
            <div className="text-sm">
              当前 <Mono>v{s.version}</Mono> · 最新 <Mono>v{s.latestVersion}</Mono>
              {hasUpdate ? <Badge className="ml-2">有新版本</Badge> : <Badge variant="secondary" className="ml-2">已是最新</Badge>}
            </div>
            <ConfirmDialog
              trigger={<Button size="sm" className="ml-auto" disabled={!hasUpdate || upgrade.isPending}>{upgrade.isPending ? <Loader2 className="animate-spin" /> : <ArrowUpCircle />} 升级</Button>}
              title={`升级到 v${s.latestVersion}？`}
              description="升级前会自动创建快照；下载新内核后会执行 sing-box check，通过后重启。"
              confirmLabel="升级"
              destructive={false}
              onConfirm={() => upgrade.mutateAsync(undefined)}
            />
          </div>
        </Section>
        <Section title="Geo 规则集缓存" actions={<Button size="sm" variant="outline" onClick={() => geo.mutate(undefined)} disabled={geo.isPending}>{geo.isPending ? <Loader2 className="animate-spin" /> : <Database />} 刷新缓存</Button>}>
          <div className="space-y-2">
            {s.geo.map((g) => (
              <div key={g.name} className="flex items-center gap-3 text-sm">
                <Mono className="w-24">{g.name}</Mono>
                <Mono className="text-muted-foreground">{g.version}</Mono>
                <span className="text-xs text-muted-foreground">{g.updatedAt ? formatBytes(g.sizeBytes) : "未缓存"}</span>
                <span className="ml-auto text-xs text-muted-foreground">{formatRelative(g.updatedAt)}</span>
              </div>
            ))}
          </div>
        </Section>
      </div>
    </div>
  );
}
