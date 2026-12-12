// 初始化向导最后一步：把向导里收集的选择落成一份能直接用的配置。
// 管理员在「密码」步骤已经创建（并登录），这里全部调用面板的普通接口，和用户在各页面手动操作走同一套校验。
// 每一步如实报告结果：失败的步骤标成 error 并停止（应用配置之前的失败不会去应用半成品），
// 可选的附加项（广告过滤规则下载等）失败只记 warn。重新运行向导时已有的同名对象会保留，不重复创建。

import { containersApi } from "@/lib/api/containers";
import { dnsApi, dnsFiltersApi, dnsRulesApi, dnsServersApi } from "@/lib/api/dns";
import { groupsApi, nodesApi, rulesApi, rulesetsApi, subscriptionsApi } from "@/lib/api/proxies";
import { configApi } from "@/lib/api/system";
import type { DnsPreset } from "@/schemas/setup";
import { BUILTIN_RULESETS } from "@/schemas/ruleset";

export const MAIN_GROUP = "节点选择";
export const AUTO_GROUP = "自动选择";

export type SetupPlan = {
  subscription: { name: string; url: string } | null;
  nodeLinks: string | null;
  dns: { preset: DnsPreset; adblock: boolean; fakeip: boolean };
  containers: string[];
};

export type StepStatus = "running" | "ok" | "warn" | "error" | "skipped";
export type StepReport = { key: string; label: string; status: StepStatus; detail: string };

export type SetupOutcome = {
  ok: boolean;
  steps: StepReport[];
  nodesAdded: number;
  containersJoined: number;
  snapshotId: string | null;
};

const ADGUARD_FILTER = "https://filters.adtidy.org/extension/chromium/filters/15.txt";
const TEST_URL = "https://www.gstatic.com/generate_204";
const PRIVATE_CIDRS = ["10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16"];

function message(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

/** 依次执行向导计划；onUpdate 在每一步状态变化时回调（用于界面显示进度）。 */
export async function runSetup(plan: SetupPlan, onUpdate: (steps: StepReport[]) => void): Promise<SetupOutcome> {
  const steps: StepReport[] = [];
  const out: SetupOutcome = { ok: false, steps, nodesAdded: 0, containersJoined: 0, snapshotId: null };
  const report = (key: string, label: string, status: StepStatus, detail = "") => {
    const i = steps.findIndex((s) => s.key === key);
    const s = { key, label, status, detail };
    if (i >= 0) steps[i] = s;
    else steps.push(s);
    onUpdate([...steps]);
  };
  // run 执行一步：抛错时标成 error 并返回 false，调用方据此停止。
  const run = async (key: string, label: string, fn: () => Promise<{ status?: StepStatus; detail?: string } | void>) => {
    report(key, label, "running");
    try {
      const r = (await fn()) ?? {};
      report(key, label, r.status ?? "ok", r.detail ?? "");
      return true;
    } catch (e) {
      report(key, label, "error", message(e));
      return false;
    }
  };

  // 1. 订阅 / 分享链接
  if (plan.subscription) {
    const sub = plan.subscription;
    const ok = await run("source", "导入订阅", async () => {
      const created = await subscriptionsApi.create({
        name: sub.name, url: sub.url, enabled: true, autoUpdateHours: 24, include: "", exclude: "", renameRules: "",
      });
      const refreshed = await subscriptionsApi.refresh(created.id);
      // 刷新失败时接口仍返回订阅本体（节点数据不动），失败原因在最新一条历史里——如实报失败，不能写成「导入 0 个」。
      const latest = refreshed.history[0];
      if (latest && !latest.ok) throw new Error(latest.message || "订阅刷新失败");
      out.nodesAdded = refreshed.nodeCount;
      if (refreshed.nodeCount === 0) throw new Error("订阅解析后没有可用节点");
      return { detail: `导入 ${refreshed.nodeCount} 个节点` };
    });
    if (!ok) return out;
  } else if (plan.nodeLinks) {
    const text = plan.nodeLinks;
    const ok = await run("source", "导入分享链接", async () => {
      const r = await nodesApi.import(text);
      out.nodesAdded = r.added;
      if (r.added === 0) throw new Error(r.errors[0] ?? "没有可导入的节点");
      return r.errors.length || r.skipped
        ? { status: "warn", detail: `导入 ${r.added} 个，跳过 ${r.skipped} 个${r.errors.length ? `：${r.errors[0]}` : ""}` }
        : { detail: `导入 ${r.added} 个节点` };
    });
    if (!ok) return out;
  } else {
    report("source", "订阅 / 节点", "skipped", "已跳过，稍后在「节点」页添加");
  }

  let hasNodes = false;
  // 2. 策略组：有节点时「节点选择」= 自动选择 + 直连 + 全部节点；没有节点时只有直连，配置仍可应用。
  if (
    !(await run("groups", "创建策略组", async () => {
      hasNodes = (await nodesApi.list()).some((n) => n.enabled);
      const existing = new Set((await groupsApi.list()).map((g) => g.tag));
      const made: string[] = [];
      if (hasNodes && !existing.has(AUTO_GROUP)) {
        await groupsApi.create({ tag: AUTO_GROUP, type: "urltest", members: [], filter: ".*", testUrl: TEST_URL, intervalSec: 300, toleranceMs: 50 });
        made.push(AUTO_GROUP);
      }
      if (!existing.has(MAIN_GROUP)) {
        await groupsApi.create({
          tag: MAIN_GROUP,
          type: "selector",
          members: hasNodes ? [AUTO_GROUP, "direct"] : ["direct"],
          filter: hasNodes ? ".*" : "",
          testUrl: TEST_URL,
          intervalSec: 300,
          toleranceMs: 50,
        });
        made.push(MAIN_GROUP);
      }
      return made.length ? { detail: made.join("、") } : { status: "skipped", detail: "已存在，保持不变" };
    }))
  )
    return out;

  // 规则集直连下载（地址是 jsdelivr 镜像，国内可直连）：不依赖节点可用，节点全挂时 sing-box 也能启动。
  const detour = "direct";
  const needSets = ["geosite-cn", "geoip-cn", "geosite-geolocation-!cn"];

  // 3. 规则集 + 路由规则：内网和 Tailscale 直连、国内直连，其余走「节点选择」（route.final）。
  if (
    !(await run("rules", "分流规则", async () => {
      const have = new Set((await rulesetsApi.list()).map((r) => r.tag));
      for (const tag of needSets) {
        if (have.has(tag)) continue;
        const url = BUILTIN_RULESETS.find((b) => b.tag === tag)?.url;
        if (!url) throw new Error(`缺少内置规则集 ${tag}`);
        await rulesetsApi.create({ tag, url, format: "binary", updateIntervalHours: 24, detour });
      }
      if ((await rulesApi.list()).length > 0) return { status: "skipped", detail: "已有路由规则，保持不变" };
      const base = { logicalMode: "and" as const, conditions: [], invert: false, enabled: true };
      await rulesApi.create({ ...base, type: "ip_cidr", values: PRIVATE_CIDRS, outbound: "direct", note: "内网与 Tailscale 直连" });
      await rulesApi.create({ ...base, type: "geosite", values: ["cn"], outbound: "direct", note: "国内域名直连" });
      await rulesApi.create({ ...base, type: "geoip", values: ["cn"], outbound: "direct", note: "国内 IP 直连" });
      return { detail: "内网 / 国内直连，其余走「节点选择」" };
    }))
  )
    return out;

  // 规则集缓存：内核应用配置时自己会下载远程规则集，面板这份缓存是给规则测试器
  // 本地展开 geosite/geoip 用的（含条数展示）。下载失败不阻断向导——内核照样能跑，
  // 只是测试器暂时只能报「无法验证」，稍后在「规则集」页手动刷新即可。
  {
    report("rulesets", "下载规则集缓存", "running");
    try {
      const all = await rulesetsApi.list();
      const stale = all.filter((r) => needSets.includes(r.tag) && !r.lastUpdated);
      if (stale.length === 0) {
        report("rulesets", "下载规则集缓存", "skipped", "已有缓存");
      } else {
        const failed: string[] = [];
        let entries = 0;
        for (const rs of stale) {
          // jsdelivr 国内偶发抖动（同一地址过几秒就通）：每个集重试两次再认输。
          let lastErr = "";
          for (let attempt = 0; attempt < 3; attempt++) {
            try {
              entries += (await rulesetsApi.refresh(rs.id)).entries;
              lastErr = "";
              break;
            } catch (e) {
              lastErr = message(e);
            }
          }
          if (lastErr) failed.push(`${rs.tag}：${lastErr}`);
        }
        if (failed.length === stale.length) {
          report("rulesets", "下载规则集缓存", "warn", `下载失败：${failed[0]}（不影响分流，可稍后在「规则集」页手动刷新）`);
        } else if (failed.length) {
          report("rulesets", "下载规则集缓存", "warn", `部分成功（${entries} 条），${failed[0]}`);
        } else {
          report("rulesets", "下载规则集缓存", "ok", `${entries} 条规则`);
        }
      }
    } catch (e) {
      report("rulesets", "下载规则集缓存", "warn", message(e));
    }
  }

  // 4. DNS：阿里（国内）+ Cloudflare（国外，经代理）+ 223.5.5.5 作为 Bootstrap；按预设决定默认上游和分流。
  const domestic = plan.dns.preset === "domestic_first";
  if (
    !(await run("dns", "DNS 预设", async () => {
      const servers = await dnsServersApi.list();
      const tags = new Set(servers.map((s) => s.tag));
      const add = async (tag: string, type: "udp" | "doh", group: "domestic" | "foreign" | "bootstrap", address: string, via: string) => {
        if (!tags.has(tag)) await dnsServersApi.create({ tag, type, group, address, detour: via, enabled: true });
      };
      await add("alidns-ip", "udp", "bootstrap", "223.5.5.5", "direct");
      await add("alidns", "doh", "domestic", "https://dns.alidns.com/dns-query", "direct");
      await add("cloudflare", "doh", "foreign", "https://cloudflare-dns.com/dns-query", hasNodes ? MAIN_GROUP : "direct");
      if ((await dnsRulesApi.list()).length === 0) {
        await dnsRulesApi.create(
          domestic
            ? { matchType: "geosite", values: ["geolocation-!cn"], server: "cloudflare", disableCache: false, enabled: true }
            : { matchType: "geosite", values: ["cn"], server: "alidns", disableCache: false, enabled: true },
        );
      }
      const cfg = await dnsApi.config();
      await dnsApi.updateConfig({ finalServer: domestic ? "alidns" : "cloudflare", fakeip: { ...cfg.fakeip, enabled: plan.dns.fakeip } });
      return { detail: `${domestic ? "国内优先" : "国外优先"} · FakeIP ${plan.dns.fakeip ? "开" : "关"}` };
    }))
  )
    return out;

  if (plan.dns.adblock) {
    // 过滤规则下载失败不影响分流，只提示。
    report("adblock", "广告过滤", "running");
    try {
      const filters = await dnsFiltersApi.list();
      const f = filters.find((x) => x.url === ADGUARD_FILTER) ?? (await dnsFiltersApi.create({ name: "AdGuard DNS filter", url: ADGUARD_FILTER, format: "adguard", enabled: true }));
      try {
        const r = await dnsFiltersApi.refresh(f.id);
        report("adblock", "广告过滤", "ok", `${r.entries} 条规则`);
      } catch (e) {
        report("adblock", "广告过滤", "warn", `已添加，规则下载失败：${message(e)}（可稍后在 DNS → 过滤里刷新）`);
      }
    } catch (e) {
      report("adblock", "广告过滤", "warn", message(e));
    }
  }

  // 5. 应用配置：sing-box 校验 + 加载，失败自动回滚。
  const apply = async (key: string, label: string) =>
    run(key, label, async () => {
      const r = await configApi.apply();
      if (!r.ok) throw new Error(r.check.output.trim() || "sing-box 校验未通过");
      out.snapshotId = r.snapshotId;
      return { detail: `用时 ${(r.durationMs / 1000).toFixed(1)} 秒` };
    });
  if (!(await apply("apply", "应用配置"))) return out;

  // 6. 容器加入代理网络（内核已在运行，加入后流量立即经过代理）。
  if (plan.containers.length) {
    const failed: string[] = [];
    report("containers", "容器加入代理", "running");
    for (const id of plan.containers) {
      try {
        await containersApi.setProxy(id, { enabled: true, outbound: "rule" });
        out.containersJoined++;
      } catch (e) {
        failed.push(message(e));
      }
    }
    if (failed.length === plan.containers.length) {
      report("containers", "容器加入代理", "error", failed[0]);
      return out;
    }
    report("containers", "容器加入代理", failed.length ? "error" : "ok",
      failed.length ? `${out.containersJoined} 个成功，${failed.length} 个失败：${failed[0]}` : `${out.containersJoined} 个容器`);
    // 保留已接入容器的配置，但部分接入失败不能把向导标为完成。
    let pending;
    try {
      pending = await configApi.pending();
    } catch (e) {
      report("apply2", "检查容器设置", "error", message(e));
      return out;
    }
    if (pending.changes.length > 0 && !(await apply("apply2", "应用容器设置"))) return out;
    if (failed.length) return out;
  } else {
    report("containers", "容器加入代理", "skipped", "已跳过，稍后在「容器」页开关");
  }

  out.ok = true;
  return out;
}
