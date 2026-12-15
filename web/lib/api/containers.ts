import { okSchema } from "@/schemas/common";
import {
  autoJoinSchema,
  containerDetailSchema,
  containerListSchema,
  containerSchema,
  dnsInjectResultSchema,
  networkSchema,
  type AutoJoin,
  type ContainerProxyInput,
  type NetworkInput,
} from "@/schemas/container";
import { request } from "./client";

export const containersApi = {
  list: () => request(containerListSchema, "GET", "/containers"),
  get: (id: string) => request(containerDetailSchema, "GET", `/containers/${id}`),
  /** 加入/移出 dockferry-net：立即生效 */
  setProxy: (id: string, input: ContainerProxyInput) =>
    request(containerSchema, "PUT", `/containers/${id}/proxy`, input),
  restart: (id: string) => request(okSchema, "POST", `/containers/${id}/restart`),
  /** 按原配置重建非 Compose 容器，将 DNS 指向代理网络网关 */
  injectDns: (id: string) => request(dnsInjectResultSchema, "POST", `/containers/${id}/dns/inject`),
};

export const networkApi = {
  get: () => request(networkSchema, "GET", "/network"),
  update: (input: NetworkInput) => request(networkSchema, "PUT", "/network", input),
  repair: () => request(networkSchema, "POST", "/network/repair"),
  getAutoJoin: () => request(autoJoinSchema, "GET", "/network/auto-join"),
  setAutoJoin: (input: AutoJoin) => request(autoJoinSchema, "PUT", "/network/auto-join", input),
};
