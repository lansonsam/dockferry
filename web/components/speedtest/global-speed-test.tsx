"use client";

import { useMemo, useState } from "react";
import {
  Activity,
  CircleCheck,
  CircleSlash,
  Gauge,
  Globe,
  Layers,
  Loader2,
  Play,
  RotateCw,
  Search,
  Server,
  Square,
  Timer,
  Trophy,
  TriangleAlert,
  Zap,
  type LucideIcon,
} from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { PageHeader, Section, StatCard } from "@/components/common/page-header";
import { EmptyState } from "@/components/common/empty-state";
import { LatencyPill, latencyDot, latencyLabel } from "@/components/common/latency-pill";
import { CountryFlag } from "@/components/common/country-flag";
import { cn, formatDuration, formatRelative } from "@/lib/utils";

export type SpeedKind = "nodes" | "groups" | "dns";
export type ItemStatus = "idle" | "queued" | "testing" | "done" | "skipped";
/** latency：null 未测，-1 超时/失败，其余为毫秒，与 LatencyPill 约定一致 */
export type SpeedItem = {
  id: string;
  kind: SpeedKind;
  name: string;
  /** 节点为协议，策略组为类型，DNS 为上游地址 */
  detail: string;
  region?: string;
  latency: number | null;
  /** 最近若干次结果，旧 → 新 */
  history: (number | null)[];
  status: ItemStatus;
  testedAt?: number;
  /** 停用 / 不适用被明确跳过：保留原延迟，不计入失败统计 */
  skipped?: boolean;
};
export type RunPhase = "idle" | "running" | "finished" | "failed" | "cancelled";
export type SpeedRun = { skipped?: number; ids?: string[]; phase: RunPhase; startedAt?: number; elapsedMs: number; error?: string };
export type SpeedSettings = { scope: SpeedKind[]; target: string; timeoutMs: number; concurrency: number; enabledOnly: boolean };

export const KIND_META: Record<SpeedKind, { label: string; icon: LucideIcon }> = {
  nodes: { label: "节点", icon: Server },
  groups: { label: "策略组", icon: Layers },
  dns: { label: "DNS 上游", icon: Globe },
};
const KINDS = Object.keys(KIND_META) as SpeedKind[];
const TARGETS = [
  { value: "https://www.gstatic.com/generate_204", label: "gstatic.com/generate_204" },
  { value: "https://cp.cloudflare.com/generate_204", label: "cp.cloudflare.com/generate_204" },
  { value: "https://www.apple.com/library/test/success.html", label: "apple.com/success.html" },
];
const BUCKETS = [
  { label: "< 100", max: 100, cls: "bg-success" },
  { label: "100–200", max: 200, cls: "bg-success/60" },
  { label: "200–400", max: 400, cls: "bg-warning" },
  { label: "400–800", max: 800, cls: "bg-caution" },
  { label: "≥ 800", max: Infinity, cls: "bg-caution/60" },
];

const ok = (ms: number | null): ms is number => ms != null && ms > 0;
const percentile = (sorted: number[], p: number) => (sorted.length ? sorted[Math.min(sorted.length - 1, Math.floor(sorted.length * p))] : null);

export function GlobalSpeedTest({
  items,
  run,
  settings,
  embedded = false,
  onSettingsChange,
  onStart,
  onStop,
  onRetest,
  onRetestFailed,
}: {
  items: SpeedItem[];
  run: SpeedRun;
  settings: SpeedSettings;
  embedded?: boolean;
  onSettingsChange?: (s: SpeedSettings) => void;
  onStart?: () => void;
  onStop?: () => void;
  onRetest?: (id: string) => void;
  onRetestFailed?: () => void;
}) {
  const runIds = run.ids && new Set(run.ids);
  const running = run.phase === "running";
  const inScope = items.filter((i) => settings.scope.includes(i.kind));
  // 失败统计只算真正测过且超时的项目：跳过的停用节点不算失败。
  const failed = inScope.filter((i) => i.status === "done" && i.latency === -1 && !i.skipped);
  const set = <K extends keyof SpeedSettings>(k: K, v: SpeedSettings[K]) => onSettingsChange?.({ ...settings, [k]: v });

  const actionButtons = (
    <>
      <Button variant="outline" disabled={running || failed.length === 0} onClick={onRetestFailed}>
        <RotateCw /> 重测失败{failed.length > 0 && <span className="tabular-nums">（{failed.length}）</span>}
      </Button>
      {running ? (
        <Button variant="destructive" onClick={onStop}>
          <Square /> 停止
        </Button>
      ) : (
        <Button disabled={inScope.length === 0} onClick={onStart}>
          <Play /> 开始测速
        </Button>
      )}
    </>
  );

  return (
    <div>
      {!embedded && (
        <PageHeader
          title="全局测速"
          description="一次检测全部节点、策略组与 DNS 上游的连通性和延迟"
          actions={actionButtons}
        />
      )}

      <div className="space-y-6">
        <Section contentClassName="flex flex-wrap items-end gap-x-6 gap-y-4">
          <Field label="测速范围">
            <ToggleGroup
              type="multiple"
              variant="outline"
              disabled={running}
              value={settings.scope}
              onValueChange={(v) => v.length && set("scope", KINDS.filter((k) => v.includes(k)))}
            >
              {KINDS.map((k) => {
                const Icon = KIND_META[k].icon;
                return (
                  <ToggleGroupItem key={k} value={k} className="gap-1.5 px-3">
                    <Icon /> {KIND_META[k].label}
                    <span className="font-mono text-xs text-muted-foreground tabular-nums">{items.filter((i) => i.kind === k).length}</span>
                  </ToggleGroupItem>
                );
              })}
            </ToggleGroup>
          </Field>
          <Field label="测速地址">
            <Select disabled={running || (settings.scope.length === 1 && settings.scope[0] === "dns")} value={settings.target} onValueChange={(v) => set("target", v)}>
              <SelectTrigger className="w-64 font-mono text-xs"><SelectValue /></SelectTrigger>
              <SelectContent>
                {TARGETS.map((t) => <SelectItem key={t.value} value={t.value} className="font-mono text-xs">{t.label}</SelectItem>)}
              </SelectContent>
            </Select>
          </Field>
          <Field label="超时">
            <Select disabled={running} value={String(settings.timeoutMs)} onValueChange={(v) => set("timeoutMs", Number(v))}>
              <SelectTrigger className="w-24"><SelectValue /></SelectTrigger>
              <SelectContent>
                {[2000, 3000, 5000, 10000].map((ms) => <SelectItem key={ms} value={String(ms)}>{ms / 1000} 秒</SelectItem>)}
              </SelectContent>
            </Select>
          </Field>
          <Field label="并发">
            <Select disabled={running} value={String(settings.concurrency)} onValueChange={(v) => set("concurrency", Number(v))}>
              <SelectTrigger className="w-20"><SelectValue /></SelectTrigger>
              <SelectContent>
                {[4, 8, 16, 32].map((n) => <SelectItem key={n} value={String(n)}>{n}</SelectItem>)}
              </SelectContent>
            </Select>
          </Field>
          <div className="flex h-8 items-center gap-2">
            <Switch id="enabled-only" disabled={running} checked={settings.enabledOnly} onCheckedChange={(v) => set("enabledOnly", v)} />
            <Label htmlFor="enabled-only" className="font-normal text-muted-foreground">只测已启用</Label>
          </div>
          {embedded && <div className="ml-auto flex items-center gap-2">{actionButtons}</div>}
        </Section>

        <RunPanel items={runIds ? inScope.filter((item) => runIds.has(item.id)) : inScope} run={run} scope={settings.scope} concurrency={settings.concurrency} />
        <Summary items={inScope} />

        <div className="grid gap-6 lg:grid-cols-5">
          <Distribution items={inScope} className="lg:col-span-3" />
          <Leaderboard items={inScope} className="lg:col-span-2" />
        </div>

        <Results items={inScope} scope={settings.scope} running={running} onRetest={onRetest} />
      </div>
    </div>
  );
}

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="space-y-1.5">
      <p className="text-xs text-muted-foreground">{label}</p>
      {children}
    </div>
  );
}

const PHASE: Record<RunPhase, { title: string; icon: LucideIcon; tone: string }> = {
  idle: { title: "尚未开始", icon: Gauge, tone: "bg-muted text-muted-foreground" },
  running: { title: "测速进行中", icon: Activity, tone: "bg-foreground/10 text-foreground" },
  finished: { title: "测速完成", icon: CircleCheck, tone: "bg-success/10 text-success" },
  failed: { title: "测速未全部完成", icon: TriangleAlert, tone: "bg-warning/10 text-warning" },
  cancelled: { title: "已停止", icon: CircleSlash, tone: "bg-muted text-muted-foreground" },
};

function RunPanel({ items, run, scope, concurrency }: { items: SpeedItem[]; run: SpeedRun; scope: SpeedKind[]; concurrency: number }) {
  // 跳过的停用节点既不参与进度百分比，也不计入待测总数。
  const measurable = items.filter((i) => i.status !== "skipped");
  const progressItems = run.phase === "idle"
    ? measurable.map((item) => ({ ...item, status: "idle" as const, latency: null }))
    : measurable;
  const done = progressItems.filter((i) => i.status === "done").length;
  const testing = measurable.filter((i) => i.status === "testing");
  const total = measurable.length;
  const skipped = (run.skipped ?? 0) + items.length - measurable.length;
  const percent = total ? Math.floor((done / total) * 100) : 0;
  const running = run.phase === "running";
  // 按已用时间线性外推，刚开始样本太少时不显示
  const eta = running && done >= concurrency ? ((run.elapsedMs / done) * (total - done)) / 1000 : null;
  const { title, icon: Icon, tone } = PHASE[run.phase];

  return (
    <section aria-label="测速进度" className="rounded-xl border bg-card p-6">
      <div className="flex flex-wrap items-center gap-4">
        <div className={cn("grid size-11 place-items-center rounded-xl", tone)}>
          <Icon className={cn("size-5", running && "motion-safe:animate-pulse")} />
        </div>
        <div className="min-w-0 flex-1">
          <p className="font-semibold">{title}</p>
          <p role="status" className="mt-0.5 truncate text-xs text-muted-foreground tabular-nums">
            {run.phase === "idle"
              ? `共 ${total} 项待测${skipped > 0 ? `（另 ${skipped} 项停用跳过）` : ""}，点击「开始测速」`
              : run.phase === "failed" && run.error
                ? run.error
                : `已测 ${done} / ${total}${skipped > 0 ? ` · 跳过 ${skipped}` : ""} · 用时 ${formatDuration(run.elapsedMs / 1000)}${eta != null ? ` · 预计剩余 ${formatDuration(eta)}` : ""}`}
          </p>
        </div>
        <span className="font-mono text-3xl font-semibold tracking-tight tabular-nums">
          {percent}
          <span className="text-base text-muted-foreground">%</span>
        </span>
      </div>

      <div role="progressbar" aria-label="总进度" aria-valuenow={percent} className="relative mt-5 h-2 overflow-hidden rounded-full bg-muted">
        <div
          className={cn("h-full rounded-full bg-foreground motion-safe:transition-[width] motion-safe:duration-500", run.phase === "failed" && "bg-warning")}
          style={{ width: `${percent}%` }}
        />
        {running && <div className="speed-sweep absolute inset-y-0 w-1/3 rounded-full bg-gradient-to-r from-transparent via-foreground/30 to-transparent" />}
      </div>

      <div className={cn("mt-5 grid gap-3", scope.length === 3 ? "sm:grid-cols-3" : scope.length === 2 ? "sm:grid-cols-2" : "")}>
          {scope.map((k) => {
          const rows = progressItems.filter((i) => i.kind === k);
          // 跳过的项（停用节点）不计入「已测 / 失败」
          const doneRows = rows.filter((i) => i.status === "done");
          const d = doneRows;
          const good = d.filter((i) => ok(i.latency)).length;
          const skipped = rows.filter((i) => i.status === "skipped").length;
          const active = rows.some((i) => i.status === "testing");
          const KindIcon = KIND_META[k].icon;
          return (
            <div key={k} className="rounded-lg border bg-background/40 px-4 py-3">
              <div className="flex items-center gap-2 text-xs">
                <KindIcon className="size-3.5 text-muted-foreground" />
                <span className="font-medium">{KIND_META[k].label}</span>
                {active && <Loader2 className="size-3 animate-spin text-muted-foreground" />}
                <span className="ml-auto font-mono text-muted-foreground tabular-nums">{d.length}/{rows.length - skipped}</span>
              </div>
              <SegmentBar rows={rows} />
              <p className="mt-2 text-xs text-muted-foreground tabular-nums">
                可用 <span className="text-foreground">{good}</span> · 失败 <span className={cn(d.length - good > 0 && "text-destructive")}>{d.length - good}</span>
                {skipped > 0 && <span> · 跳过 {skipped}</span>}
              </p>
            </div>
          );
        })}
      </div>

      {testing.length > 0 && (
        <div className="mt-4 flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
          <span className="mr-1">正在测试</span>
          {testing.slice(0, 8).map((i) => (
            <span key={i.id} className="inline-flex items-center gap-1 rounded-md bg-muted px-1.5 py-0.5 text-foreground">
              <Loader2 className="size-3 animate-spin text-muted-foreground" />
              {i.name}
            </span>
          ))}
          {testing.length > 8 && <span>+{testing.length - 8}</span>}
        </div>
      )}
    </section>
  );
}

/** 每一项一格：直观看到哪些已出结果、哪些超时 */
function SegmentBar({ rows }: { rows: SpeedItem[] }) {
  return (
    <div className="mt-2.5 flex h-1.5 gap-px overflow-hidden rounded-full">
      {rows.map((i) => (
        <span
          key={i.id}
          className={cn(
            "h-full flex-1 transition-colors",
            i.status === "done" ? latencyDot(i.latency) : i.status === "testing" ? "bg-foreground/40 motion-safe:animate-pulse" : i.status === "skipped" ? "bg-muted-foreground/20" : "bg-muted",
          )}
        />
      ))}
    </div>
  );
}

function Summary({ items }: { items: SpeedItem[] }) {
  const done = items.filter((i) => i.status === "done");
  const skipped = items.filter((i) => i.status === "skipped");
  const okRows = done.filter((i) => ok(i.latency));
  const sorted = okRows.map((i) => i.latency as number).sort((a, b) => a - b);
  const avg = sorted.length ? Math.round(sorted.reduce((a, b) => a + b, 0) / sorted.length) : null;
  const best = okRows.filter((i) => i.kind === "nodes").reduce<SpeedItem | null>((b, i) => (!b || (i.latency as number) < (b.latency as number) ? i : b), null);
  const timeouts = done.length - okRows.length;
  const dash = <span className="text-muted-foreground">—</span>;

  return (
    <div className="grid gap-4 sm:grid-cols-2 xl:grid-cols-4">
      <StatCard
        label="可用率"
        icon={<CircleCheck className="size-4" />}
        value={done.length ? <>{Math.round((okRows.length / done.length) * 100)}<span className="text-lg text-muted-foreground">%</span></> : dash}
        hint={`${okRows.length} 可用 / ${done.length} 已测${skipped.length ? ` · ${skipped.length} 跳过` : ""}`}
      />
      <StatCard
        label="平均延迟"
        icon={<Timer className="size-4" />}
        value={avg != null ? <>{avg}<span className="text-lg text-muted-foreground"> ms</span></> : dash}
        hint={sorted.length ? `中位 ${percentile(sorted, 0.5)} ms · P90 ${percentile(sorted, 0.9)} ms` : "暂无数据"}
      />
      <StatCard
        label="超时 / 失败"
        icon={<TriangleAlert className="size-4" />}
        value={done.length ? <span className={cn(timeouts > 0 && "text-destructive")}>{timeouts}</span> : dash}
        hint={!done.length ? "暂无数据" : timeouts > 0 ? "可点「重测失败」单独重试" : "全部可达"}
      />
      <StatCard
        label="最快节点"
        icon={<Zap className="size-4" />}
        value={best ? <>{best.latency}<span className="text-lg text-muted-foreground"> ms</span></> : dash}
        hint={best ? <span className="inline-flex items-center gap-1.5">{best.region && <CountryFlag code={best.region} />}{best.name}</span> : "暂无数据"}
      />
    </div>
  );
}

function Distribution({ items, className }: { items: SpeedItem[]; className?: string }) {
  const done = items.filter((i) => i.status === "done");
  const counts = BUCKETS.map((b, idx) => done.filter((i) => ok(i.latency) && i.latency < b.max && (idx === 0 || i.latency >= BUCKETS[idx - 1].max)).length);
  const bars = [...BUCKETS.map((b, i) => ({ ...b, count: counts[i] })), { label: "超时", max: 0, cls: "bg-destructive", count: done.length - counts.reduce((a, b) => a + b, 0) }];
  const peak = Math.max(1, ...bars.map((b) => b.count));

  return (
    <Section title="延迟分布" description="按延迟区间统计已出结果的项目" className={className}>
      {done.length === 0 ? (
        <Placeholder text="测速完成后显示分布" />
      ) : (
        <div className="flex h-44 items-end gap-1 sm:gap-3">
          {bars.map((b) => (
            <Tooltip key={b.label}>
              <TooltipTrigger asChild>
                <div className="flex h-full flex-1 flex-col items-center justify-end gap-2">
                  <span className="font-mono text-xs tabular-nums">{b.count}</span>
                  <div
                    className={cn("w-full rounded-md motion-safe:transition-[height] motion-safe:duration-500", b.count ? b.cls : "bg-muted")}
                    style={{ height: `${Math.max(4, (b.count / peak) * 100)}%` }}
                  />
                  <span className="text-[10px] whitespace-nowrap text-muted-foreground sm:text-xs">{b.label}</span>
                </div>
              </TooltipTrigger>
              <TooltipContent>{b.label === "超时" ? "超时或失败" : `${b.label} ms`}：{b.count} 项（{Math.round((b.count / done.length) * 100)}%）</TooltipContent>
            </Tooltip>
          ))}
        </div>
      )}
    </Section>
  );
}

function Leaderboard({ items, className }: { items: SpeedItem[]; className?: string }) {
  const top = items.filter((i) => i.kind === "nodes" && i.status === "done" && ok(i.latency)).sort((a, b) => (a.latency as number) - (b.latency as number)).slice(0, 5);
  const worst = Math.max(1, ...top.map((i) => i.latency as number));
  return (
    <Section title="最快节点" description="当前延迟最低的 5 个节点" actions={<Trophy className="size-4 text-muted-foreground" />} className={className}>
      {top.length === 0 ? (
        <Placeholder text="暂无可用节点结果" />
      ) : (
        <ol className="space-y-3">
          {top.map((i, idx) => (
            <li key={i.id} className="flex items-center gap-3">
              <span className={cn("grid size-5 shrink-0 place-items-center rounded-full font-mono text-[11px]", idx === 0 ? "bg-foreground text-background" : "bg-muted text-muted-foreground")}>{idx + 1}</span>
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-1.5">
                  <CountryFlag code={i.region} />
                  <span className="truncate">{i.name}</span>
                </div>
                <div className="mt-1 h-1 overflow-hidden rounded-full bg-muted">
                  <div className={cn("h-full rounded-full", latencyDot(i.latency))} style={{ width: `${((i.latency as number) / worst) * 100}%` }} />
                </div>
              </div>
              <span className="font-mono text-xs tabular-nums">{i.latency} ms</span>
            </li>
          ))}
        </ol>
      )}
    </Section>
  );
}

function Placeholder({ text }: { text: string }) {
  return <div className="grid h-44 place-items-center rounded-lg border border-dashed text-xs text-muted-foreground">{text}</div>;
}

type Filter = "all" | "ok" | "bad";
type Sort = "latency" | "name";

function Results({ items, scope, running, onRetest }: { items: SpeedItem[]; scope: SpeedKind[]; running: boolean; onRetest?: (id: string) => void }) {
  const [tab, setTab] = useState<"all" | SpeedKind>("all");
  const [q, setQ] = useState("");
  const [filter, setFilter] = useState<Filter>("all");
  const [sort, setSort] = useState<Sort>("latency");
  const activeTab = tab === "all" || scope.includes(tab) ? tab : "all";

  const rows = useMemo(() => {
    const kw = q.trim().toLowerCase();
    const rank = (i: SpeedItem) => (i.status === "skipped" ? 3e9 : ok(i.latency) ? i.latency : i.latency === -1 ? 1e9 : 2e9);
    return items
      .filter((i) => (activeTab === "all" || i.kind === activeTab)
        && (!kw || i.name.toLowerCase().includes(kw) || i.detail.toLowerCase().includes(kw))
        && (filter === "all" || (filter === "ok" ? i.status === "done" && ok(i.latency) : i.status === "done" && i.latency === -1 && !i.skipped)))
      .sort((a, b) => (sort === "name" ? a.name.localeCompare(b.name, "zh-CN") : rank(a) - rank(b)));
  }, [items, activeTab, q, filter, sort]);

  return (
    <Section title="测速结果" description={`${rows.length} 项`} contentClassName="space-y-4">
      <div className="flex flex-wrap items-center gap-3">
        <Tabs value={activeTab} onValueChange={(v) => setTab(v as typeof tab)}>
          <TabsList>
            <TabsTrigger value="all" className="px-3">全部</TabsTrigger>
            {scope.map((k) => <TabsTrigger key={k} value={k} className="px-3">{KIND_META[k].label}</TabsTrigger>)}
          </TabsList>
        </Tabs>
        <div className="relative w-full sm:w-60">
          <Search className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索名称或地址" className="pl-9" />
        </div>
        <div className="ml-auto flex items-center gap-2">
          <ToggleGroup type="single" variant="outline" value={filter} onValueChange={(v) => v && setFilter(v as Filter)}>
            <ToggleGroupItem value="all" className="px-3">全部</ToggleGroupItem>
            <ToggleGroupItem value="ok" className="px-3">可用</ToggleGroupItem>
            <ToggleGroupItem value="bad" className="px-3">失败</ToggleGroupItem>
          </ToggleGroup>
          <Select value={sort} onValueChange={(v) => setSort(v as Sort)}>
            <SelectTrigger className="w-32"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="latency">按延迟排序</SelectItem>
              <SelectItem value="name">按名称排序</SelectItem>
            </SelectContent>
          </Select>
        </div>
      </div>

      {rows.length === 0 ? (
        <EmptyState icon={Search} title="没有匹配的结果" className="py-10" />
      ) : (
        <div className="overflow-hidden rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="pl-4">名称</TableHead>
                <TableHead>类型</TableHead>
                <TableHead className="hidden md:table-cell">详情</TableHead>
                <TableHead className="hidden lg:table-cell">最近 10 次</TableHead>
                <TableHead className="hidden sm:table-cell">测速时间</TableHead>
                <TableHead className="pr-4 text-right">延迟</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((i) => {
                const KindIcon = KIND_META[i.kind].icon;
                return (
                  <TableRow key={i.id} className={cn(i.status === "testing" && "bg-muted/40")}>
                    <TableCell className="pl-4">
                      <div className="flex items-center gap-2">
                        {i.kind === "nodes" ? <CountryFlag code={i.region} /> : <KindIcon className="size-3.5 text-muted-foreground" />}
                        <span className="font-medium">{i.name}</span>
                      </div>
                    </TableCell>
                    <TableCell className="text-muted-foreground">{KIND_META[i.kind].label}</TableCell>
                    <TableCell className="hidden font-mono text-xs text-muted-foreground md:table-cell">{i.detail}</TableCell>
                    <TableCell className="hidden lg:table-cell"><Sparkline values={i.history} /></TableCell>
                    <TableCell className="hidden text-xs text-muted-foreground sm:table-cell">
                      {i.status === "skipped" ? "已跳过（停用）" : i.status === "queued" ? "排队中" : i.status === "testing" ? "测试中…" : formatRelative(i.testedAt ?? null)}
                    </TableCell>
                    <TableCell className="pr-4 text-right">
                      <LatencyPill
                        ms={i.latency}
                        loading={i.status === "testing"}
                        onTest={running || !onRetest || i.status === "skipped" ? undefined : () => onRetest(i.id)}
                      />
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </div>
      )}
    </Section>
  );
}

/** 历史延迟迷你柱：高度按本行最大值归一，超时画满高的红色细柱 */
function Sparkline({ values }: { values: (number | null)[] }) {
  const slots = [...Array(Math.max(0, 10 - values.length)).fill(undefined), ...values.slice(-10)] as (number | null | undefined)[];
  const peak = Math.max(1, ...values.filter(ok));
  return (
    <div className="flex h-5 w-28 items-end gap-0.5" aria-label="最近 10 次延迟">
      {slots.map((v, idx) => (
        <span
          key={idx}
          title={v === undefined ? undefined : latencyLabel(v)}
          className={cn("flex-1 rounded-[2px]", v === undefined || v === null ? "bg-muted" : latencyDot(v), v === -1 && "opacity-70")}
          style={{ height: v === undefined || v === null ? "15%" : v === -1 ? "100%" : `${Math.max(15, (v / peak) * 100)}%` }}
        />
      ))}
    </div>
  );
}
