const PRIVATE_CIDRS = ["10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16"];

/** 比较两条规则的值集合是否相同（忽略顺序）。 */
function sameValues(a: readonly string[], b: readonly string[]): boolean {
  if (a.length !== b.length) return false;
  const set = new Set(a);
  return set.size === b.length && b.every((v) => set.has(v));
}


type RuleMatch = { type: string; values: string[]; enabled: boolean; invert: boolean; outbound: string };

export function missingDirectRules(existing: RuleMatch[]) {
  const wanted: { type: "ip_cidr" | "geosite" | "geoip"; values: string[]; note: string }[] = [
    { type: "ip_cidr", values: PRIVATE_CIDRS, note: "内网与 Tailscale 直连" },
    { type: "geosite", values: ["cn"], note: "国内域名直连" },
    { type: "geoip", values: ["cn"], note: "国内 IP 直连" },
  ];
  return wanted.filter((w) => !existing.some(
    (r) => r.enabled && !r.invert && r.type === w.type && r.outbound === "direct" && sameValues(r.values, w.values),
  ));
}
