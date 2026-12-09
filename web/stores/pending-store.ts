"use client";

import { create } from "zustand";
import type { PendingChange } from "@/schemas/system";

/** 草稿（待应用改动）的界面状态；权威数据来自 GET /config/pending */
type PendingState = {
  changes: PendingChange[];
  setChanges: (c: PendingChange[]) => void;
  diffOpen: boolean;
  setDiffOpen: (v: boolean) => void;
  /** 最近一次应用失败的 sing-box check 输出 */
  lastError: string | null;
  setLastError: (e: string | null) => void;
};

export const usePendingStore = create<PendingState>()((set) => ({
  changes: [],
  setChanges: (changes) => set({ changes }),
  diffOpen: false,
  setDiffOpen: (diffOpen) => set({ diffOpen }),
  lastError: null,
  setLastError: (lastError) => set({ lastError }),
}));
