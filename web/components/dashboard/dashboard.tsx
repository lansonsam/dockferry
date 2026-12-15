"use client";

import { useSpeed } from "@/components/common/speed-progress";

import Link from "next/link";
import { useEffect, useMemo, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Loader2, MoreHorizontal, RefreshCw, Zap } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { PageHeader, Section, StatCard } from "@/components/common/page-header";
import { TrafficChart } from "@/components/common/traffic-chart";
import { ByteText, Mono } from "@/components/common/format";
import { CountryFlag } from "@/components/common/country-flag";
import { ErrorState } from "@/components/common/empty-state";
import { useNodes, useOverview } from "@/hooks/queries";
import { useActionMutation } from "@/hooks/use-api";
import { useTrafficStream } from "@/lib/ws/channels";
import { configApi, overviewApi } from "@/lib/api/system";
import { qk } from "@/lib/query-keys";
import { PROXY_MODE_LABEL, type ProxyMode } from "@/schemas/common";
import { formatBytes, formatDuration, formatNumber, formatPercent, formatSpeed } from "@/lib/utils";
import type { Overview } from "@/schemas/system";

function TopList({ items }: { items: { label: React.ReactNode; key: string; value: string; ratio: number }[] }) {
  if (items.length === 0) return <p className="py-8 text-center text-muted-foreground">暂无数据</p>;
  return (
    <ol className="space-y-4">
      {items.map((it) => (
        <li key={it.key} className="space-y-1.5">
          <div className="flex items-center gap-3">
            <span className="min-w-0 flex-1 truncate">{it.label}</span>
            <span className="font-mono text-xs text-muted-foreground tabular-nums">{it.value}</span>
          </div>
          <div className="h-1 overflow-hidden rounded-full bg-muted">
            <div className="h-full rounded-full bg-foreground/60" style={{ width: `${Math.max(3, it.ratio * 100)}%` }} />
          </div>
        </li>
      ))}
    </ol>
  );
}

function SplitBar({ label, direct, proxy }: { label: string; direct: number; proxy: number }) {
  const total = direct + proxy || 1;
  return (
    <div className="space-y-2.5">
      <div className="flex items-baseline justify-between">
        <span className="text-muted-foreground">{label}</span>
        <span className="font-mono font-medium tabular-nums">{formatBytes(direct + proxy)}</span>
      </div>
      <div className="flex h-1.5 gap-0.5 overflow-hidden rounded-full">
        <div className="rounded-full bg-foreground" style={{ width: `${(proxy / total) * 100}%` }} />
        <div className="rounded-full bg-muted-foreground/30" style={{ width: `${(direct / total) * 100}%` }} />
      </div>
      <div className="flex justify-between text-xs text-muted-foreground">
        <span>代理 <ByteText bytes={proxy} /></span>
        <span>直连 <ByteText bytes={direct} /></span>
      </div>
    </div>
  );
}

export function Dashboard() {
  const overview = useOverview();
  if (overview.error) return <ErrorState error={overview.error} onRetry={() => void overview.refetch()} />;
  const data = overview.data;
  if (!data) return <><PageHeader title="仪表盘" /><Skeleton className="h-32" /></>;
  if ("panel" in data) {
    return (
      <>
        <PageHeader title="仪表盘" description={`Go 后端 v${data.panel.version} · 已运行 ${formatDuration(data.panel.uptimeSec)}`} />
        <Section title="网关尚未接入">
          <p className="text-sm text-muted-foreground">当前可管理面板账号并查看服务日志。容器代理、DNS 和流量统计暂不可用。</p>
          <Button variant="outline" size="sm" className="mt-4" asChild><Link href="/monitor/logs">查看面板日志</Link></Button>
        </Section>
      </>
    );
  }
  return <GatewayDashboard overview={data} />;
}

/** 每秒更新一次的「当前时间」，用于判断实时速率点是否已陈旧（不在 render 里调用 Date.now）。 */
function useNow(intervalMs = 1000): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), intervalMs);
    return () => clearInterval(t);
  }, [intervalMs]);
  return now;
}

function GatewayDashboard({ overview: o }: { overview: Overview }) {
  const qc = useQueryClient();
  const { data: nodes } = useNodes();
  const [liveWindow, setLiveWindow] = useState<60 | 300>(60);
  const { points, receivedAt } = useTrafficStream(liveWindow);
  // 实时速率只取「当前仍新鲜」的点：内核停止 / 断流后不再把陈旧历史点显示为当前实时速率。
  // 以最后一次新帧接收时间与当前时间比较（10 秒窗口），过期时显示 0 并标注停滞。
  const now = useNow();
  const last = points[points.length - 1];
  const stale = !last || now - receivedAt > 10_000;
  const current = stale ? { up: 0, down: 0 } : last;
  const regionByName = useMemo(() => new Map((nodes ?? []).map((n) => [n.name, n.region])), [nodes]);

  const setMode = useActionMutation((mode: ProxyMode) => overviewApi.setMode(mode), {
    invalidate: [qk.overview(), qk.settings(), qk.egress()],
    success: (_, m) => `已切换到${PROXY_MODE_LABEL[m]}模式`,
  });
  const { test, progress } = useSpeed();
  const reload = useActionMutation(
    async () => {
      const p = await configApi.pending();
      if (p.changes.length) return configApi.apply();
      await new Promise((r) => setTimeout(r, 600));
      return null;
    },
    { success: (r) => (r ? "已应用待处理改动并重载" : "配置已重载"), onSuccess: () => void qc.invalidateQueries() },
  );

  const maxOf = (arr: { bytes?: number; count?: number }[]) => Math.max(1, ...arr.map((x) => x.bytes ?? x.count ?? 0));
  const busy = progress?.phase === "running" || reload.isPending;

  return (
    <>
      <PageHeader
        title="仪表盘"
        actions={
          <>
            <ToggleGroup type="single" variant="outline" value={o?.mode} onValueChange={(v) => v && setMode.mutate(v as ProxyMode)} disabled={setMode.isPending}>
              {(["rule", "global", "direct"] as const).map((m) => (
                <ToggleGroupItem key={m} value={m} className="px-4">
                  {PROXY_MODE_LABEL[m]}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button variant="outline" size="icon" aria-label="更多操作" disabled={busy}>
                  {busy ? <Loader2 className="animate-spin" /> : <MoreHorizontal />}
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem onClick={() => reload.mutate(undefined)}><RefreshCw /> 重载配置</DropdownMenuItem>
                <DropdownMenuItem onClick={() => void test((nodes ?? []).filter((n) => n.enabled).map((n) => n.id))} disabled={!nodes}><Zap /> 批量测速</DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </>
        }
      />

      {/* 4 个大数字 */}
      <div className="grid gap-5 sm:grid-cols-2 xl:grid-cols-4">
        {o ? (
          <>
            <StatCard label="下载速率" value={<Mono className="text-[1em]">{formatSpeed(current.down)}</Mono>} hint={stale ? "实时数据已停滞（内核未运行或已断流）" : <>上传 {formatSpeed(current.up)}</>} />
            <StatCard label="活跃连接" value={formatNumber(o.activeConnections)} />
            <StatCard
              label="走代理的容器"
              value={
                <span>
                  {o.containers.proxied}
                  <span className="text-xl font-normal text-muted-foreground"> / {o.containers.total}</span>
                </span>
              }
            />
            <StatCard label="今日流量" value={formatBytes(o.trafficToday.direct + o.trafficToday.proxy)} hint={`代理 ${formatPercent(o.trafficToday.proxy / (o.trafficToday.direct + o.trafficToday.proxy || 1), 0)}`} />
          </>
        ) : (
          Array.from({ length: 4 }, (_, i) => <Skeleton key={i} className="h-[132px] rounded-xl" />)
        )}
      </div>

      {/* 1 个大图表 */}
      <Section
        className="mt-5"
        title="实时速率"
        actions={
          <div className="flex flex-wrap items-center gap-4 text-xs text-muted-foreground">
            <span className="flex items-center gap-2"><span className="w-4 border-t-2 border-chart-down" /> 下载</span>
            <span className="flex items-center gap-2"><span className="w-4 border-t-2 border-dashed border-chart-up" /> 上传</span>
            <ToggleGroup
              type="single"
              variant="outline"
              size="sm"
              value={String(liveWindow)}
              onValueChange={(v) => v && setLiveWindow(Number(v) as 60 | 300)}
            >
              <ToggleGroupItem value="60" className="h-7 px-2.5 text-xs">1 分钟</ToggleGroupItem>
              <ToggleGroupItem value="300" className="h-7 px-2.5 text-xs">5 分钟</ToggleGroupItem>
            </ToggleGroup>
          </div>
        }
      >
        <TrafficChart data={points} height={300} />
      </Section>

      {/* 其余往下排 */}
      <div className="mt-5 grid gap-5 lg:grid-cols-2">
        <Section title="流量">
          {o ? (
            <div className="space-y-6">
              <SplitBar label="今日" {...o.trafficToday} />
              <SplitBar label="本月" {...o.trafficMonth} />
            </div>
          ) : (
            <Skeleton className="h-32" />
          )}
          {o && (
            <div className="mt-6 grid grid-cols-3 gap-4 border-t pt-5 text-center">
              <div>
                <div className="font-mono text-lg font-semibold tabular-nums">{formatNumber(o.dns.queriesToday)}</div>
                <div className="text-xs text-muted-foreground">DNS 查询</div>
              </div>
              <div>
                <div className="font-mono text-lg font-semibold tabular-nums">{formatPercent(o.dns.blockRate)}</div>
                <div className="text-xs text-muted-foreground">拦截率</div>
              </div>
              <div>
                <div className="font-mono text-lg font-semibold tabular-nums">{formatPercent(o.dns.cacheHitRate)}</div>
                <div className="text-xs text-muted-foreground">缓存命中</div>
              </div>
            </div>
          )}
        </Section>

        <Section title="Top 5">
          <Tabs defaultValue="containers">
            <TabsList className="mb-5">
              <TabsTrigger value="containers">容器</TabsTrigger>
              <TabsTrigger value="domains">域名</TabsTrigger>
              <TabsTrigger value="nodes">节点</TabsTrigger>
            </TabsList>
            <TabsContent value="containers">
              <TopList items={(o?.top.containers ?? []).map((x) => ({ key: x.name, label: x.name, value: formatBytes(x.bytes), ratio: x.bytes / maxOf(o?.top.containers ?? []) }))} />
            </TabsContent>
            <TabsContent value="domains">
              <TopList items={(o?.top.domains ?? []).map((x) => ({ key: x.domain, label: <Mono>{x.domain}</Mono>, value: `${formatNumber(x.count)} 次`, ratio: x.count / maxOf(o?.top.domains ?? []) }))} />
            </TabsContent>
            <TabsContent value="nodes">
              <TopList
                items={(o?.top.nodes ?? []).map((x) => ({
                  key: x.name,
                  label: (
                    <span className="inline-flex items-center gap-2">
                      <CountryFlag code={regionByName.get(x.name)} /> {x.name}
                    </span>
                  ),
                  value: formatBytes(x.bytes),
                  ratio: x.bytes / maxOf(o?.top.nodes ?? []),
                }))}
              />
            </TabsContent>
          </Tabs>
          <div className="mt-5 text-right">
            <Link href="/monitor/traffic" className="text-xs text-muted-foreground hover:text-foreground">查看流量统计 →</Link>
          </div>
        </Section>
      </div>
    </>
  );
}
