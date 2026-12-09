"use client";

import { create } from "zustand";
import { persist } from "zustand/middleware";

export type WsStatus = "idle" | "connecting" | "open" | "reconnecting";

type UiState = {
  commandOpen: boolean;
  setCommandOpen: (v: boolean) => void;
  /** 实时通道连接状态（顶栏状态灯用） */
  wsStatus: WsStatus;
  setWsStatus: (s: WsStatus) => void;
  nodeView: "card" | "table";
  setNodeView: (v: "card" | "table") => void;
};

export const useUiStore = create<UiState>()(
  persist(
    (set) => ({
      commandOpen: false,
      setCommandOpen: (commandOpen) => set({ commandOpen }),
      wsStatus: "idle",
      setWsStatus: (wsStatus) => set({ wsStatus }),
      nodeView: "card",
      setNodeView: (nodeView) => set({ nodeView }),
    }),
    { name: "dockferry-ui", partialize: (s) => ({ nodeView: s.nodeView }) },
  ),
);
