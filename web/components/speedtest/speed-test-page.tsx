"use client";

import { useEffect } from "react";
import { ErrorState } from "@/components/common/empty-state";
import { useSpeed } from "@/components/common/speed-progress";
import { Skeleton } from "@/components/ui/skeleton";
import { useDnsServers, useGroups, useNodes } from "@/hooks/queries";
import { PROTOCOL_LABEL } from "@/schemas/node";
import { GROUP_TYPE_LABEL } from "@/schemas/group";
import { GlobalSpeedTest, type SpeedItem } from "./global-speed-test";

type Target = Pick<SpeedItem, "id" | "kind" | "name" | "detail" | "region"> & {
  enabled: boolean;
  canTestDisabled?: boolean;
  initialLatency: number | null;
  initialTestedAt?: number;
};

export function SpeedTestPage({ embedded = false }: { embedded?: boolean }) {
  const nodes = useNodes();
  const groups = useGroups();
  const dns = useDnsServers();
  const { global: speed, setSuppressFloating } = useSpeed();
  const { settings, setSettings, samples, run, tasks, start, stop } = speed;

  useEffect(() => {
    setSuppressFloating(true);
    return () => setSuppressFloating(false);
  }, [setSuppressFloating]);

  const queries = [nodes, groups, dns];
  const failed = queries.find((q) => q.isError && !q.data);
  if (failed) return <ErrorState error={failed.error} onRetry={() => void failed.refetch()} />;
  if (!nodes.data || !groups.data || !dns.data) return <Skeleton className="h-72 rounded-xl" />;

  const targets: Target[] = [
    ...nodes.data.map((n) => ({
      kind: "nodes" as const,
      id: n.id,
      name: n.name,
      detail: PROTOCOL_LABEL[n.protocol],
      region: n.region,
      enabled: n.enabled,
      initialLatency: n.latency,
      initialTestedAt: n.testedAt ? Date.parse(n.testedAt) : undefined,
    })),
    ...groups.data.map((g) => ({
      kind: "groups" as const,
      id: g.id,
      name: g.tag,
      detail: GROUP_TYPE_LABEL[g.type],
      enabled: true,
      initialLatency: null,
    })),
    ...dns.data.map((s) => ({
      kind: "dns" as const,
      id: s.id,
      name: s.tag,
      detail: s.address,
      enabled: s.enabled,
      canTestDisabled: (!s.detour || s.detour === "direct") && !["doq", "dhcp"].includes(s.type),
      initialLatency: s.latency,
    })),
  ];

  const items: SpeedItem[] = targets
    .filter((t) => t.enabled || !settings.enabledOnly)
    .map((t) => {
      const id = t.kind + ":" + t.id;
      const sample = samples[id];
      const latency = sample ? sample.latency : t.initialLatency;
      const testedAt = sample ? sample.testedAt : t.initialTestedAt;
      const hasDone = sample ? sample.testedAt != null : t.initialLatency != null;
      // 关闭「只测已启用」后停用节点也会列出，但它们不在内核出站里无法探测：
      // 明确标记为跳过并保留原延迟（不参与失败统计，也不覆写为 -1）。
      const skipped = !t.enabled && !t.canTestDisabled;
      return {
        id,
        kind: t.kind,
        name: t.name,
        detail: t.detail,
        region: t.region,
        latency,
        testedAt,
        history: sample?.history ?? (t.initialLatency != null ? [t.initialLatency] : []),
        status: skipped
          ? "skipped"
          : tasks?.active.has(id)
            ? "testing"
            : tasks?.pending.has(id)
              ? "queued"
              : hasDone
                ? "done"
                : "idle",
        skipped,
      };
    });

  const enqueue = (filter: (i: SpeedItem) => boolean) => {
    // 跳过的停用节点不在内核出站里，不能探测：不再入队（它们保持「已跳过」状态）
    const queue = items
      .filter((i) => i.status !== "skipped" && settings.scope.includes(i.kind) && filter(i))
      .map((i) => ({ id: i.id, kind: i.kind }));
    void start(queue, items.filter((i) => i.skipped && settings.scope.includes(i.kind) && filter(i)).length);
  };

  return (
    <GlobalSpeedTest
      items={items}
      run={run}
      settings={settings}
      embedded={embedded}
      onSettingsChange={setSettings}
      onStart={() => enqueue(() => true)}
      onStop={stop}
      onRetest={(id) => enqueue((item) => item.id === id)}
      onRetestFailed={() => enqueue((item) => item.latency === -1)}
    />
  );
}
