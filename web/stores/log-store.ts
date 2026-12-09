"use client";

import { create } from "zustand";
import type { LogLevel } from "@/schemas/monitor";

type StreamKey = "logs" | "dns" | "connections";

type LogState = {
  paused: Record<StreamKey, boolean>;
  togglePaused: (k: StreamKey) => void;
  setPaused: (k: StreamKey, v: boolean) => void;
  levels: LogLevel[];
  setLevels: (l: LogLevel[]) => void;
};

export const useLogStore = create<LogState>()((set) => ({
  paused: { logs: false, dns: false, connections: false },
  togglePaused: (k) => set((s) => ({ paused: { ...s.paused, [k]: !s.paused[k] } })),
  setPaused: (k, v) => set((s) => ({ paused: { ...s.paused, [k]: v } })),
  levels: ["info", "warn", "error"],
  setLevels: (levels) => set({ levels }),
}));
