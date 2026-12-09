/** Query Key 约定（设计文档 7.4） */
export const qk = {
  overview: () => ["overview"] as const,
  egress: () => ["egress"] as const,
  nodes: {
    all: ["nodes"] as const,
    list: (filters?: Record<string, unknown>) => ["nodes", "list", filters ?? {}] as const,
    detail: (id: string) => ["nodes", "detail", id] as const,
  },
  subscriptions: { all: ["subscriptions"] as const, list: () => ["subscriptions", "list"] as const },
  groups: { all: ["groups"] as const, list: () => ["groups", "list"] as const },
  rules: { all: ["rules"] as const, list: () => ["rules", "list"] as const },
  rulesets: { all: ["rulesets"] as const, list: () => ["rulesets", "list"] as const },
  containers: {
    all: ["containers"] as const,
    list: () => ["containers", "list"] as const,
    detail: (id: string) => ["containers", "detail", id] as const,
  },
  network: { get: () => ["network"] as const, autoJoin: () => ["network", "auto-join"] as const },
  dns: {
    servers: () => ["dns", "servers"] as const,
    rules: () => ["dns", "rules"] as const,
    records: () => ["dns", "records"] as const,
    filters: () => ["dns", "filters"] as const,
    config: () => ["dns", "config"] as const,
    stats: () => ["dns", "stats"] as const,
    cache: (q?: string) => ["dns", "cache", q ?? ""] as const,
  },
  traffic: { history: (range: string, groupBy: string) => ["traffic", "history", range, groupBy] as const },
  config: {
    pending: () => ["config", "pending"] as const,
    current: () => ["config", "current"] as const,
    override: () => ["config", "override"] as const,
  },
  snapshots: { list: () => ["snapshots", "list"] as const },
  core: () => ["core"] as const,
  settings: () => ["settings"] as const,
  auth: {
    sessions: () => ["auth", "sessions"] as const,
    tokens: () => ["auth", "tokens"] as const,
    access: () => ["auth", "access"] as const,
  },
};
