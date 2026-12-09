"use client";

import { useMutation, useQueryClient, type QueryKey } from "@tanstack/react-query";
import { toast } from "sonner";
import { qk } from "@/lib/query-keys";

/**
 * 会产生草稿的 mutation：成功后 invalidate ['config','pending'] 与相关列表，并提示“已加入待应用改动”。
 */
export function useDraftMutation<TVars, TData>(
  fn: (vars: TVars) => Promise<TData>,
  opts: {
    invalidate: QueryKey[];
    success?: string | ((data: TData, vars: TVars) => string);
    onSuccess?: (data: TData, vars: TVars) => void;
    silent?: boolean;
  },
) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: fn,
    onSuccess: (data, vars) => {
      for (const key of opts.invalidate) void qc.invalidateQueries({ queryKey: key });
      void qc.invalidateQueries({ queryKey: qk.config.pending() });
      if (!opts.silent) {
        const msg = typeof opts.success === "function" ? opts.success(data, vars) : opts.success;
        toast.success(msg ?? "已保存为草稿", { description: "改动已加入待应用列表，点击底部「应用」后生效" });
      }
      opts.onSuccess?.(data, vars);
    },
    onError: (e) => toast.error(e.message),
  });
}

/** 立即生效的 mutation（不进草稿） */
export function useActionMutation<TVars, TData>(
  fn: (vars: TVars) => Promise<TData>,
  opts: {
    invalidate?: QueryKey[];
    success?: string | ((data: TData, vars: TVars) => string);
    onSuccess?: (data: TData, vars: TVars) => void;
  } = {},
) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: fn,
    onSuccess: (data, vars) => {
      for (const key of opts.invalidate ?? []) void qc.invalidateQueries({ queryKey: key });
      const msg = typeof opts.success === "function" ? opts.success(data, vars) : opts.success;
      if (msg) toast.success(msg);
      opts.onSuccess?.(data, vars);
    },
    onError: (e) => toast.error(e.message),
  });
}
