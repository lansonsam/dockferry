import { okSchema } from "@/schemas/common";
import {
  autoJoinSchema,
  containerDetailSchema,
  containerListSchema,
  containerSchema,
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
};

export const networkApi = {
  get: () => request(networkSchema, "GET", "/network"),
  update: (input: NetworkInput) => request(networkSchema, "PUT", "/network", input),
  repair: () => request(networkSchema, "POST", "/network/repair"),
  getAutoJoin: () => request(autoJoinSchema, "GET", "/network/auto-join"),
  setAutoJoin: (input: AutoJoin) => request(autoJoinSchema, "PUT", "/network/auto-join", input),
};
