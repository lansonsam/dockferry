/**
 * 仅 mock 模式：保存在 Next 服务端进程内存里的“后端”状态。
 * 初始化状态需要被 proxy.ts 读取（决定是否跳转 /setup），所以不能只放在浏览器里。
 * dev server 重启后恢复为未初始化。
 */
type MockServerState = {
  initialized: boolean;
  lease?: { token: string; expires: number };
  /** 初始化向导里设置的管理员密码 */
  password: string | null;
};

const g = globalThis as unknown as { __dockferryMockServer?: MockServerState };

export function mockServerState(): MockServerState {
  if (!g.__dockferryMockServer) g.__dockferryMockServer = { initialized: false, password: null };
  return g.__dockferryMockServer;
}

export const isMockMode = () => process.env.NEXT_PUBLIC_USE_MOCK === "1";

/** 与真实后端一致，读取状态本身不会领取初始化凭证。 */
export function mockSetupStatus(s: MockServerState) {
  return {
    initialized: s.initialized,
    hasPassword: !!s.password,
    setupAuthorized: false,
    version: "0.1.0",
    panelOnly: false,
    features: s.initialized ? ["proxies", "settings", "config", "monitor", "security", "backup", "dns", "containers"] : [],
  };
}
