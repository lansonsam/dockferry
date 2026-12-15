"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { z } from "zod";
import { connectionsSnapshotSchema, logLineSchema, systemEventSchema, trafficTickSchema, type ConnectionsSnapshot, type SystemEvent, type TrafficTick } from "@/schemas/monitor";
import { dnsLogSchema } from "@/schemas/dns";
import { trafficApi } from "@/lib/api/system";
import { mergeFrames, padPoints } from "./live-frames";
import { useChannel, type ChannelStatus } from "./use-websocket";

// 逐条容错解析批次：即使某条未知字段或异常行出现，也不会导致整批日志被静默丢弃。
const logBatch = z.union([z.array(z.unknown()), z.unknown().transform((x) => [x])]).transform((arr) => {
  const out: z.output<typeof logLineSchema>[] = [];
  for (const item of arr) {
    const r = logLineSchema.safeParse(item);
    if (r.success) out.push(r.data);
  }
  return out;
});
const dnsBatch = z.union([z.array(dnsLogSchema), dnsLogSchema.transform((l) => [l])]);

export type TrafficPoint = TrafficTick & { t: number };

/**
 * /ws/traffic + /api/v1/traffic/live：
 * 挂载或切换时间窗口时先从后端后台常驻环形缓冲恢复最近 maxPoints 秒的真实曲线，
 * 再续接 /ws/traffic 每秒推送，避免关闭/刷新网页后图表归零。
 */
export function useTrafficStream(maxPoints = 60) {
  const [frames, setFrames] = useState<{ real: TrafficPoint[]; receivedAt: number }>({ real: [], receivedAt: 0 });
  const merge = useCallback((incoming: TrafficPoint[], live: boolean) => {
    if (!incoming.length) return;
    const receivedAt = Date.now();
    setFrames((prev) => mergeFrames(prev, incoming, live, maxPoints, receivedAt));
  }, [maxPoints]);
  useEffect(() => {
    let cancelled = false;
    void trafficApi.live(maxPoints).then((res) => {
      if (!cancelled) merge(res.points, false);
    }).catch(() => {});
    return () => { cancelled = true; };
  }, [maxPoints, merge]);
  useChannel("traffic", trafficTickSchema, (tick) => merge([tick], true));
  return { points: padPoints(frames.real, maxPoints), receivedAt: frames.receivedAt };
}

/** /ws/connections：全量快照 */
export function useConnectionsStream(paused = false) {
  const [snap, setSnap] = useState<ConnectionsSnapshot | null>(null);
  const pausedRef = useRef(paused);
  useEffect(() => {
    pausedRef.current = paused;
  }, [paused]);
  useChannel("connections", connectionsSnapshotSchema, (s) => {
    if (!pausedRef.current) setSnap(s);
  });
  return snap;
}

/** /ws/events：系统事件（配置应用、订阅刷新、内核状态等），供刷新查询、弹提示 */
export function useSystemEvents(onEvent: (e: SystemEvent) => void, enabled = true) {
  useChannel("events", systemEventSchema, onEvent, { enabled });
}

/**
 * 环形缓冲 + 每帧批量 setState（设计文档 7.5）
 * 新数据在前；暂停时继续接收但不刷新界面（计入 buffered）。
 */
function useRingStream<T>(max: number, paused: boolean) {
  const [items, setItems] = useState<T[]>([]);
  const [buffered, setBuffered] = useState(0);
  const queue = useRef<T[]>([]);
  const frame = useRef<number | null>(null);
  const pausedRef = useRef(paused);

  const flush = useCallback(() => {
    frame.current = null;
    if (pausedRef.current || queue.current.length === 0) return;
    const batch = queue.current.reverse();
    queue.current = [];
    setItems((prev) => {
      const next = batch.concat(prev);
      return next.length > max ? next.slice(0, max) : next;
    });
    setBuffered(0);
  }, [max]);

  useEffect(() => {
    pausedRef.current = paused;
    if (!paused && queue.current.length) frame.current = requestAnimationFrame(flush);
  }, [paused, flush]);

  const push = useCallback(
    (batch: T[]) => {
      queue.current.push(...batch);
      if (queue.current.length > max) queue.current = queue.current.slice(-max);
      if (pausedRef.current) setBuffered(queue.current.length);
      else if (frame.current == null) frame.current = requestAnimationFrame(flush);
    },
    [flush, max],
  );

  useEffect(() => () => {
    if (frame.current != null) cancelAnimationFrame(frame.current);
  }, []);

  const clear = useCallback(() => {
    queue.current = [];
    setItems([]);
    setBuffered(0);
  }, []);
  return { items, buffered, clear, push };
}

export function useLogStream(paused: boolean, max = 5000) {
  const s = useRingStream<z.output<typeof logLineSchema>>(max, paused);
  useChannel("logs", logBatch, s.push);
  return s;
}

export function useDnsStream(paused: boolean, max = 5000) {
  const s = useRingStream<z.output<typeof dnsLogSchema>>(max, paused);
  const [channelStatus, setChannelStatus] = useState<ChannelStatus>("connecting");
  useChannel("dns", dnsBatch, s.push, { onStatus: setChannelStatus });
  return { ...s, channelStatus };
}
