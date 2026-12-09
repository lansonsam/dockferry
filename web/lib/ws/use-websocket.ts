"use client";

import { useEffect, useRef } from "react";
import type { z } from "zod";
import { USE_MOCK } from "@/lib/api/client";
import { useUiStore } from "@/stores/ui-store";

export type ChannelName = "traffic" | "connections" | "logs" | "dns" | "events";

let openCount = 0;
let reconnectCount = 0;
function report() {
  useUiStore.getState().setWsStatus(reconnectCount > 0 ? "reconnecting" : openCount > 0 ? "open" : "idle");
}

/**
 * 订阅一个实时频道（/ws/<name>）。
 * - 真实模式：原生 WebSocket，指数退避重连（1s → 30s），页面切到后台时断开
 * - mock 模式：订阅 mocks/live 的定时器
 * 消息先经过 Zod 校验，不合法的丢弃。
 */
export function useChannel<S extends z.ZodType>(
  channel: ChannelName,
  schema: S,
  onMessage: (msg: z.output<S>) => void,
  opts: { enabled?: boolean; query?: string } = {},
) {
  const { enabled = true, query = "" } = opts;
  const handler = useRef(onMessage);
  useEffect(() => {
    handler.current = onMessage;
  });

  useEffect(() => {
    if (!enabled) return;
    let disposed = false;
    let cleanup: (() => void) | null = null;
    let retry = 0;
    let retryTimer: ReturnType<typeof setTimeout> | null = null;
    let counted = false;
    let reconnecting = false;

    const deliver = (raw: unknown) => {
      const parsed = schema.safeParse(raw);
      if (parsed.success) handler.current(parsed.data);
    };
    const setOpen = (v: boolean) => {
      if (v && !counted) openCount++;
      if (!v && counted) openCount--;
      counted = v;
      report();
    };
    const setReconnecting = (v: boolean) => {
      if (v && !reconnecting) reconnectCount++;
      if (!v && reconnecting) reconnectCount--;
      reconnecting = v;
      report();
    };

    const connect = async () => {
      if (disposed) return;
      if (USE_MOCK) {
        const { subscribe } = await import("@/mocks/live");
        if (disposed) return;
        cleanup = subscribe(channel, deliver as never);
        setOpen(true);
        return;
      }
      const proto = window.location.protocol === "https:" ? "wss:" : "ws:";
      const ws = new WebSocket(`${proto}//${window.location.host}/ws/${channel}${query}`);
      ws.onopen = () => {
        retry = 0;
        setReconnecting(false);
        setOpen(true);
      };
      ws.onmessage = (ev) => {
        try {
          deliver(JSON.parse(String(ev.data)));
        } catch {
          /* 忽略非 JSON */
        }
      };
      ws.onclose = () => {
        setOpen(false);
        if (disposed || document.hidden) return;
        setReconnecting(true);
        const delay = Math.min(30_000, 1000 * 2 ** retry++);
        retryTimer = setTimeout(connect, delay);
      };
      cleanup = () => {
        ws.onclose = null;
        ws.close();
      };
    };

    const disconnect = () => {
      cleanup?.();
      cleanup = null;
      if (retryTimer) clearTimeout(retryTimer);
      setOpen(false);
      setReconnecting(false);
    };

    const onVisibility = () => {
      if (document.hidden) disconnect();
      else if (!cleanup) void connect();
    };

    void connect();
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      disposed = true;
      document.removeEventListener("visibilitychange", onVisibility);
      disconnect();
    };
  }, [channel, schema, enabled, query]);
}
