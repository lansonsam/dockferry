import { networkSchema } from "@/schemas/container";
import {
  envCheckListSchema,
  setupResultSchema,
  setupStatusSchema,
  type DatabaseChoice,
  type SetupComplete,
  type SetupNetwork,
} from "@/schemas/setup";
import { request } from "./client";

/** 首次运行向导（设计文档 3.3 / 7.2） */
export const setupApi = {
  claim: () => request(setupStatusSchema, "POST", "/setup/claim"),
  status: () => request(setupStatusSchema, "GET", "/setup/status"),
  /** 环境检查：Docker socket、nftables、TPROXY、sing-box、端口、Tailscale */
  check: () => request(envCheckListSchema, "POST", "/setup/check"),
  /** 一键创建代理网络（立即执行） */
  createNetwork: (input: SetupNetwork) => request(networkSchema, "POST", "/setup/network", input),
  /** 提交向导结果：设置密码、写入订阅 / 节点、DNS 预设、容器加入代理网络，然后签发会话 */
  complete: (input: SetupComplete) => request(setupResultSchema, "POST", "/setup/complete", input),
  /** 创建管理员（并登录）；database 为空时用环境变量指定的数据库，否则默认 SQLite */
  completePanel: (password: string, database?: DatabaseChoice | null) =>
    request(setupResultSchema, "POST", "/setup/complete", {
      password,
      ...(database ? { database: database.driver === "sqlite" ? { driver: "sqlite" } : database } : {}),
    }),
};
