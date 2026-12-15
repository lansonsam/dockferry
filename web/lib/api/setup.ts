import { networkSchema } from "@/schemas/container";
import {
  envCheckListSchema,
  setupSubscriptionSchema,
  setupResultSchema,
  setupStatusSchema,
  type DatabaseChoice,
  type SetupNetwork,
} from "@/schemas/setup";
import { request } from "./client";

/** 首次运行向导（设计文档 3.3 / 7.2） */
export const setupApi = {
  importSubscription: (input: { name: string; url: string }) => request(setupSubscriptionSchema, "POST", "/setup/subscription", input),
  claim: () => request(setupStatusSchema, "POST", "/setup/claim"),
  status: () => request(setupStatusSchema, "GET", "/setup/status"),
  /** 环境检查：Docker socket、nftables、TPROXY、sing-box、端口、Tailscale */
  check: () => request(envCheckListSchema, "POST", "/setup/check"),
  /** 一键创建代理网络（立即执行） */
  createNetwork: (input: SetupNetwork) => request(networkSchema, "POST", "/setup/network", input),
  complete: (snapshotId: string) => request(setupResultSchema, "POST", "/setup/complete", { snapshotId }),
  admin: (password: string, database?: DatabaseChoice | null) =>
    request(setupResultSchema, "POST", "/setup/admin", {
      password,
      ...(database ? { database: database.driver === "sqlite" ? { driver: "sqlite" } : database } : {}),
    }),
};
