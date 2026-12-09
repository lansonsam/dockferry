"use client";

import { useMutation, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Switch } from "@/components/ui/switch";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { containersApi } from "@/lib/api/containers";
import { qk } from "@/lib/query-keys";
import type { Container } from "@/schemas/container";

/** 设置容器代理（加入 / 移出 dockferry-net、切换出站）：立即生效，乐观更新 */
export function useContainerProxy() {
  const qc = useQueryClient();
  const restart = useMutation({
    mutationFn: (c: Container) => containersApi.restart(c.id),
    onSuccess: (_, c) => {
      toast.success(`${c.name} 已重启`);
      void qc.invalidateQueries({ queryKey: qk.containers.all });
    },
    onError: (e) => toast.error(e.message),
  });
  const mutation = useMutation({
    mutationFn: ({ c, enabled, outbound }: { c: Container; enabled: boolean; outbound: string }) =>
      containersApi.setProxy(c.id, { enabled, outbound }),
    onMutate: async ({ c, enabled, outbound }) => {
      await qc.cancelQueries({ queryKey: qk.containers.list() });
      const prev = qc.getQueryData<Container[]>(qk.containers.list());
      qc.setQueryData<Container[]>(qk.containers.list(), (o) => o?.map((x) => (x.id === c.id ? { ...x, proxied: enabled, outbound } : x)));
      return { prev };
    },
    onError: (e, { c }, ctx) => {
      qc.setQueryData(qk.containers.list(), ctx?.prev);
      toast.error(`${c.name}：${e.message}`, { description: "已回滚" });
    },
    onSuccess: (_, { c, enabled }) => {
      const changedMembership = enabled !== c.proxied;
      if (!changedMembership) {
        toast.success(`${c.name} 出站已更新`);
        return;
      }
      toast.success(enabled ? `${c.name} 已加入 dockferry-net` : `${c.name} 已移出 dockferry-net`, {
        description: "已建立的长连接不会自动切换，可能需要重启容器",
        action: { label: "重启容器", onClick: () => restart.mutate(c) },
        duration: 8000,
      });
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: qk.containers.all });
      void qc.invalidateQueries({ queryKey: qk.network.get() });
      void qc.invalidateQueries({ queryKey: qk.overview() });
    },
  });
  return { mutation, restart };
}

export function ContainerProxyToggle({ container, onToggle }: { container: Container; onToggle: (enabled: boolean) => void }) {
  const isHost = container.networks.some((n) => n.name === "host");
  const disabled = container.state !== "running" || isHost;
  const sw = (
    <Switch
      checked={container.proxied}
      disabled={disabled && !container.proxied}
      onCheckedChange={onToggle}
      aria-label={`${container.name} 走代理`}
    />
  );
  if (!disabled) return sw;
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span>{sw}</span>
      </TooltipTrigger>
      <TooltipContent>{isHost ? "host 网络模式的容器无法加入 dockferry-net" : "容器未运行"}</TooltipContent>
    </Tooltip>
  );
}
