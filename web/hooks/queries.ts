"use client";

import { createContext, useContext, useMemo } from "react";
import { useQuery } from "@tanstack/react-query";
import { qk } from "@/lib/query-keys";
import { groupsApi, nodesApi, rulesetsApi, subscriptionsApi, rulesApi } from "@/lib/api/proxies";
import { containersApi } from "@/lib/api/containers";
import { dnsApi, dnsServersApi } from "@/lib/api/dns";
import { overviewApi, settingsApi } from "@/lib/api/system";
import { USE_MOCK } from "@/lib/api/client";

export const useNodes = () => useQuery({ queryKey: qk.nodes.list(), queryFn: nodesApi.list });
export const useSubscriptions = () => useQuery({ queryKey: qk.subscriptions.list(), queryFn: subscriptionsApi.list });
export const useGroups = () => useQuery({ queryKey: qk.groups.list(), queryFn: groupsApi.list });
export const useRules = () => useQuery({ queryKey: qk.rules.list(), queryFn: rulesApi.list });
export const useRulesets = () => useQuery({ queryKey: qk.rulesets.list(), queryFn: rulesetsApi.list });
export const useDnsServers = () => useQuery({ queryKey: qk.dns.servers(), queryFn: dnsServersApi.list });
export const useDnsConfig = () => useQuery({ queryKey: qk.dns.config(), queryFn: dnsApi.config });
export const useSettings = () => useQuery({ queryKey: qk.settings(), queryFn: settingsApi.get });
export const useOverview = () =>
  useQuery({ queryKey: qk.overview(), queryFn: overviewApi.get, refetchInterval: 5000 });
export function useGatewayAvailable() {
  const { data } = useOverview();
  return USE_MOCK || (data !== undefined && !("panel" in data));
}
/** 容器列表只在后端报告 containers 功能时请求（非 Linux / 没有 Docker 时接口返回 503，不反复失败重试） */
export function useContainers(refetchInterval: number | false = 3000) {
  const gateway = useGatewayAvailable();
  const features = useFeatures();
  return useQuery({ queryKey: qk.containers.list(), queryFn: containersApi.list, refetchInterval, enabled: gateway || features.has("containers") });
}
export const InitialFeatures = createContext("");
/** 网关概览就绪前已接入的功能模块（overview.features） */
export function useFeatures(): ReadonlySet<string> {
  const { data } = useOverview();
  const list = data && "panel" in data ? data.features : undefined;
  const initial = useContext(InitialFeatures);
  return useMemo(() => new Set(list ?? (data ? [] : initial.split(",").filter(Boolean))), [list, data, initial]);
}
export const useEgress = () =>
  useQuery({ queryKey: qk.egress(), queryFn: overviewApi.egress, staleTime: 60_000 });
