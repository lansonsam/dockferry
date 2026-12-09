import { networkSchema } from "@/schemas/container";
import {
  envCheckListSchema,
  setupResultSchema,
  setupStatusSchema,
  type SetupComplete,
  type SetupNetwork,
} from "@/schemas/setup";
import { request } from "./client";

/** 首次运行向导（设计文档 3.3 / 7.2） */
export const setupApi = {
  status: () => request(setupStatusSchema, "GET", "/setup/status"),
  /** 环境检查：Docker socket、nftables、TPROXY、sing-box、端口、Tailscale */
  check: () => request(envCheckListSchema, "POST", "/setup/check"),
  /** 一键创建代理网络（立即执行） */
  createNetwork: (input: SetupNetwork) => request(networkSchema, "POST", "/setup/network", input),
  /** 提交向导结果：设置密码、写入订阅 / 节点、DNS 预设、容器加入代理网络，然后签发会话 */
  complete: (input: SetupComplete) => request(setupResultSchema, "POST", "/setup/complete", input),
  completePanel: (password: string) => request(setupResultSchema, "POST", "/setup/complete", { password }),
};
