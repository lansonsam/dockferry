"use client";

import { createContext, useCallback, useContext, useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Activity, CircleCheck, TriangleAlert, X } from "lucide-react";
import { toast } from "sonner";
import { nodesApi, groupsApi } from "@/lib/api/proxies";
import { dnsServersApi } from "@/lib/api/dns";
import { measureDelay } from "@/lib/api/speedtest";
import { qk } from "@/lib/query-keys";
import { cn } from "@/lib/utils";
import type { Node } from "@/schemas/node";
import type { SpeedKind, SpeedRun, SpeedSettings } from "@/components/speedtest/global-speed-test";

type Kind = "nodes" | "dns" | "group" | "global";
type Measurement = { skipped?: boolean; id: string; latency: number | null };
type Progress = {
  kind: Kind;
  total: number;
  done: number;
  available: number;
  pending: Set<string>;
  phase: "running" | "finished" | "failed";
};

export type GlobalSample = {
  latency: number | null;
  testedAt?: number;
  history: (number | null)[];
};

export type GlobalTarget = {
  id: string; // `${kind}:${rawId}`
  kind: SpeedKind;
};

type GlobalTasks = { pending: Set<string>; active: Set<string> };

const INITIAL_SETTINGS: SpeedSettings = {
  scope: ["nodes", "groups", "dns"],
  target: "https://www.gstatic.com/generate_204",
  timeoutMs: 5000,
  concurrency: 8,
  enabledOnly: true,
};

type Speed = {
  progress: Progress | null;
  test: (ids: string[], kind?: Exclude<Kind, "global">) => Promise<void>;
  /** 全局测速（节点 / 策略组 / DNS 上游），状态在切页或切 Tab 后继续保留 */
  global: {
    settings: SpeedSettings;
    setSettings: (next: SpeedSettings) => void;
    samples: Record<string, GlobalSample>;
    run: SpeedRun;
    tasks?: GlobalTasks;
    start: (queue: GlobalTarget[], skipped?: number) => Promise<void>;
    stop: () => void;
  };
  /** 当全局测速面板可见时隐藏右下角重复浮层 */
  setSuppressFloating: (suppress: boolean) => void;
};

const SpeedContext = createContext<Speed | null>(null);
const labels: Record<Kind, string> = {
  nodes: "节点测速",
  dns: "DNS 上游测速",
  group: "策略组测速",
  global: "全局测速",
};

export function useSpeed() {
  const value = useContext(SpeedContext);
  if (!value) throw new Error("缺少测速上下文");
  return value;
}

export function SpeedProvider({ children }: { children: React.ReactNode }) {
  const qc = useQueryClient();
  const [progress, setProgress] = useState<Progress | null>(null);
  const [suppressFloating, setSuppressFloating] = useState(false);
  const [settings, setSettingsState] = useState<SpeedSettings>(INITIAL_SETTINGS);
  const [samples, setSamples] = useState<Record<string, GlobalSample>>({});
  const [run, setRun] = useState<SpeedRun>({ phase: "idle", elapsedMs: 0 });
  const [tasks, setTasks] = useState<GlobalTasks>();

  const busy = useRef(false);
  const controllerRef = useRef<AbortController | null>(null);
  const settingsRef = useRef(settings);

  useEffect(() => {
    settingsRef.current = settings;
  }, [settings]);

  useEffect(() => () => controllerRef.current?.abort(), []);

  useEffect(() => {
    if (!progress || progress.phase === "running") return;
    const timer = setTimeout(() => setProgress(null), 6000);
    return () => clearTimeout(timer);
  }, [progress]);

  useEffect(() => {
    if (run.phase !== "running") return;
    const timer = window.setInterval(() => {
      const now = Date.now();
      setRun((r) => (r.phase === "running" ? { ...r, elapsedMs: now - (r.startedAt ?? now) } : r));
    }, 500);
    return () => window.clearInterval(timer);
  }, [run.phase]);

  const setSettings = useCallback((next: SpeedSettings) => {
    setSettingsState(next);
    setRun((r) => (r.phase === "running" ? r : { phase: "idle", elapsedMs: 0 }));
  }, []);

  const test = useCallback(async (input: string[], kind: Exclude<Kind, "global"> = "nodes") => {
    if (busy.current) {
      toast.info("已有测速任务进行中");
      return;
    }
    const ids = [...new Set(input)];
    if (!ids.length) {
      toast.info("没有可测速的项目");
      return;
    }
    busy.current = true;
    const pending = new Set(ids);
    let done = 0;
    let available = 0;
    let total = ids.length;
    const update = (phase: Progress["phase"]) =>
      setProgress({ kind, total, done, available, pending: new Set(phase === "running" ? pending : []), phase });
    const record = (rows: Measurement[]) => {
      for (const row of rows) {
        pending.delete(row.id);
        if (row.skipped) { total--; continue; }
        done++;
        if (row.latency !== null && row.latency > 0) available++;
      }
      update("running");
    };
    update("running");
    try {
      if (kind === "dns") {
        const results = await Promise.allSettled(
          ids.map(async (id) => {
            try {
              const server = await dnsServersApi.test(id);
              const testedAt = Date.now();
              const ms = server.latency != null && server.latency > 0 ? server.latency : -1;
              setSamples((prev) => {
                const k = `dns:${id}`;
                return { ...prev, [k]: { latency: ms, testedAt, history: [...(prev[k]?.history ?? []), ms].slice(-10) } };
              });
              record([{ id, latency: server.latency }]);
            } catch (error) {
              record([{ id, latency: null }]);
              throw error;
            }
          }),
        );
        void qc.invalidateQueries({ queryKey: qk.dns.servers() });
        if (results.some((r) => r.status === "rejected")) throw new Error("部分上游测速请求失败");
      } else if (kind === "group") {
        const rows = await groupsApi.test(ids[0]);
        total = rows.length;
        record(rows);
        void qc.invalidateQueries({ queryKey: qk.nodes.all });
      } else {
        await nodesApi.delay(ids, (rows) => {
          const batch = new Map(rows.filter((r) => !r.skipped).map((r) => [r.id, r.latency]));
          const testedAtIso = new Date().toISOString();
          const testedAtMs = Date.now();
          qc.setQueryData<Node[]>(qk.nodes.list(), (old) =>
            old?.map((n) => (batch.has(n.id) ? { ...n, latency: batch.get(n.id) ?? -1, testedAt: testedAtIso } : n)),
          );
          setSamples((prev) => {
            const next = { ...prev };
            for (const row of rows) {
              if (row.skipped) continue;
              const k = `nodes:${row.id}`;
              const ms = row.latency != null && row.latency > 0 ? row.latency : -1;
              next[k] = { latency: ms, testedAt: testedAtMs, history: [...(prev[k]?.history ?? []), ms].slice(-10) };
            }
            return next;
          });
          record(rows);
        });
      }
      update("finished");
    } catch (error) {
      update("failed");
      toast.error((error as Error).message);
    } finally {
      busy.current = false;
    }
  }, [qc]);

  const startGlobal = useCallback(async (queue: GlobalTarget[], skipped = 0) => {
    if (busy.current || controllerRef.current) {
      toast.info("已有测速任务进行中");
      return;
    }
    if (!queue.length) {
      toast.info("没有可测速的项目");
      return;
    }    busy.current = true;
    const cfg = settingsRef.current;
    const controller = new AbortController();
    controllerRef.current = controller;
    const startedAt = Date.now();
    const ids = queue.map((item) => item.id);
    const pending = new Set(ids);
    const active = new Set<string>();
    const nodePending = new Set(queue.filter((item) => item.kind === "nodes").map((item) => item.id.slice("nodes:".length)));
    let done = 0;
    let available = 0;
    let index = 0;
    let error: string | undefined;

    const publish = (phase: Progress["phase"] = "running") => {
      setTasks(phase === "running" ? { pending: new Set(pending), active: new Set(active) } : undefined);
      setProgress({
        kind: "global",
        total: ids.length,
        done,
        available,
        pending: phase === "running" ? new Set(nodePending) : new Set(),
        phase,
      });
    };

    setRun({ phase: "running", ids: [...ids], skipped, startedAt, elapsedMs: 0 });
    publish("running");

    async function worker() {
      while (index < queue.length && !controller.signal.aborted) {
        const item = queue[index++];
        const { kind, id } = item;
        const rawId = id.slice(kind.length + 1);
        pending.delete(id);
        active.add(id);
        publish("running");
        let latency = -1;
        try {
          const ms = await measureDelay(kind, rawId, cfg.target, cfg.timeoutMs, controller.signal);
          if (ms === "skipped") {
            active.delete(id);
            nodePending.delete(rawId);
            ids.splice(ids.indexOf(id), 1);
            skipped++;
            setRun((r) => ({ ...r, ids: [...ids], skipped }));
            publish();
            continue;
          }
          if (ms != null && ms > 0) latency = ms;
        } catch (e) {
          if (!controller.signal.aborted) {
            error ??= e instanceof Error ? e.message : "请求失败";
          }
        }
        if (controller.signal.aborted) return;
        active.delete(id);
        if (kind === "nodes") nodePending.delete(rawId);
        done++;
        if (latency > 0) available++;
        const testedAt = Date.now();
        setSamples((prev) => ({
          ...prev,
          [id]: { latency, testedAt, history: [...(prev[id]?.history ?? []), latency].slice(-10) },
        }));
        // 节点测速结果实时回写到节点列表缓存，切回节点视图立刻看到新延迟
        if (kind === "nodes") {
          const iso = new Date(testedAt).toISOString();
          qc.setQueryData<Node[]>(qk.nodes.list(), (old) =>
            old?.map((n) => (n.id === rawId ? { ...n, latency, testedAt: iso } : n)),
          );
        }
        publish("running");
      }
    }

    await Promise.all(Array.from({ length: Math.min(cfg.concurrency, queue.length) }, worker));
    if (controllerRef.current !== controller) return;
    controllerRef.current = null;
    busy.current = false;
    const aborted = controller.signal.aborted;
    publish(aborted ? "finished" : error ? "failed" : "finished");
    setRun({
      phase: aborted ? "cancelled" : error ? "failed" : "finished",
      ids,
      skipped,
      startedAt,
      elapsedMs: Date.now() - startedAt,
      error,
    });
    void qc.invalidateQueries({ queryKey: qk.nodes.all });
    void qc.invalidateQueries({ queryKey: qk.dns.servers() });
  }, [qc]);

  const stopGlobal = useCallback(() => {
    if (!controllerRef.current) return;
    controllerRef.current.abort();
    controllerRef.current = null;
    busy.current = false;
    setTasks(undefined);
    setProgress(null);
    const now = Date.now();
    setRun((r) => ({ ...r, phase: "cancelled", elapsedMs: now - (r.startedAt ?? now) }));
    void qc.invalidateQueries({ queryKey: qk.nodes.all });
    void qc.invalidateQueries({ queryKey: qk.dns.servers() });
  }, [qc]);

  const showFloating = progress && !(suppressFloating && progress.kind === "global");

  return (
    <SpeedContext.Provider
      value={{
        progress,
        test,
        global: { settings, setSettings, samples, run, tasks, start: startGlobal, stop: stopGlobal },
        setSuppressFloating,
      }}
    >
      {children}
      {showFloating && <SpeedProgress progress={progress} dismiss={() => setProgress(null)} />}
    </SpeedContext.Provider>
  );
}

function SpeedProgress({ progress, dismiss }: { progress: Progress; dismiss: () => void }) {
  const { kind, done, total, available, phase } = progress;
  const running = phase === "running";
  const unknown = running && kind === "group";
  const percent = total ? Math.floor((done / total) * 100) : 0;
  const Icon = running ? Activity : phase === "failed" ? TriangleAlert : CircleCheck;
  return (
    <section aria-label={labels[kind]} className="fixed right-4 bottom-24 z-40 w-[min(22rem,calc(100vw-2rem))] rounded-2xl border bg-card/95 p-4 shadow-xl backdrop-blur-lg motion-safe:animate-in motion-safe:slide-in-from-bottom-2 motion-safe:fade-in sm:right-7">
      <div className="flex items-center gap-3">
        <div className={cn("grid size-9 place-items-center rounded-xl bg-sky-500/10 text-sky-600 dark:text-sky-400",
          phase === "finished" && "bg-success/10 text-success", phase === "failed" && "bg-warning/10 text-warning")}>
          <Icon className={cn("size-5", running && "motion-safe:animate-pulse")} />
        </div>
        <div className="flex-1">
          <p className="text-sm font-semibold">{labels[kind]}{running ? "中" : phase === "failed" ? "未全部完成" : "完成"}</p>
          <p role="status" className="mt-0.5 text-xs tabular-nums text-muted-foreground">
            {unknown ? "正在检测组内成员" : `已测 ${done} / ${total} · 可用 ${available} · 不可用 ${done - available}`}
          </p>
        </div>
        {!unknown && <span className="font-mono text-sm font-medium tabular-nums">{percent}%</span>}
        {!running && <button type="button" aria-label="关闭测速结果" className="cursor-pointer rounded p-1 hover:bg-muted" onClick={dismiss}><X className="size-4" /></button>}
      </div>
      <div role="progressbar" aria-label={labels[kind]} aria-valuenow={unknown ? undefined : percent} className="relative mt-3 h-1.5 overflow-hidden rounded-full bg-muted">
        <div className={cn("h-full rounded-full bg-gradient-to-r from-sky-500 to-teal-400 motion-safe:transition-[width] motion-safe:duration-500",
          phase === "failed" && "from-amber-500 to-orange-400")} style={{ width: `${percent}%` }} />
        {running && <div className="speed-sweep absolute inset-y-0 w-1/3 rounded-full bg-gradient-to-r from-transparent via-sky-400/60 to-transparent" />}
      </div>
    </section>
  );
}
