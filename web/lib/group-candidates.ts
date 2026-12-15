export const AUTO_EXCLUDE = String.raw`倍率|信息|流量|到期|官网|剩余|重置|订阅|公告|套餐|失效|过期|星链|starlink|非洲|南非|尼日利亚|肯尼亚|埃及|摩洛哥|加纳|(^|[^0-9.])([2-9]|[1-9][0-9]+)(\.[0-9]+)?\s*[x×倍]|[x×]\s*([2-9]|[1-9][0-9]+)`;

/** 与 internal/groupfilter 同步。手选不占自动名额，精确匹配不截断。 */
export function matchedNodes(g: { members: string[]; type: string; filter: string; excludeFilter?: string }, nodes: { name: string; enabled: boolean }[]) {
  if (!g.filter) return [];
  const include = new RegExp(g.filter, "i");
  const exclude = g.excludeFilter ? new RegExp(g.excludeFilter, "i") : null;
  const names = nodes.filter((n) => n.enabled && !g.members.includes(n.name) && include.test(n.name) && !exclude?.test(n.name)).map((n) => n.name);
  return g.type === "urltest" && g.filter === ".*" ? names.slice(0, 24) : names;
}
