import { missingDirectRules } from "@/lib/setup-rules";
import { AUTO_EXCLUDE, matchedNodes } from "@/schemas/group";
// 初始化向导最后一步：把向导里收集的选择落成一份能直接用的配置。
// 管理员在「密码」步骤已经创建（仅持向导凭证），这里全部调用面板的普通接口，和用户在各页面手动操作走同一套校验。
// 每一步如实报告结果：失败的步骤标成 error 并停止（应用配置之前的失败不会去应用半成品），
// 可选的附加项（广告过滤规则下载等）失败只记 warn。重新运行向导时已有的同名对象会保留，不重复创建。

import { setupApi } from "@/lib/api/setup";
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
function message(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

/** 依次执行向导计划；onUpdate 在每一步状态变化时回调（用于界面显示进度）。
 * resume.createdSubscriptionId 是上一次已创建但刷新失败的订阅 ID（非敏感）；重试直接刷新它，
 * 不重复创建同名订阅。会话存储里只记 ID，不记订阅地址。 */
export async function runSetup(
  plan: SetupPlan,
  onUpdate: (steps: StepReport[]) => void,
  resume?: {
    initialized?: boolean;
    imported?: number;
    onImport: (count: number) => void;
    createdSubscriptionId?: string;
    onSubscriptionCreated?: (id: string) => void;
  },
): Promise<SetupOutcome> {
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
  if (resume?.imported !== undefined) {
    out.nodesAdded = resume.imported;
    report("source", "订阅 / 节点", "skipped", `已导入 ${resume.imported} 个节点`);
  } else if (plan.subscription) {
    const sub = plan.subscription;
    const ok = await run("source", "导入订阅", async () => {
      if (!resume?.initialized) {
        const result = await setupApi.importSubscription(sub);
        out.nodesAdded = result.nodeCount;
        return { detail: "导入 " + result.nodeCount + " 个节点" };
      }
      // 已登录用户重新运行向导时仍使用普通订阅权限。
      const input = { ...sub, enabled: true, autoUpdateHours: 24, include: "", exclude: "", renameRules: "" };
      const { id } = resume.createdSubscriptionId
        ? await subscriptionsApi.update(resume.createdSubscriptionId, input)
        : await subscriptionsApi.create(input);
      resume.onSubscriptionCreated?.(id);
      const refreshed = await subscriptionsApi.refresh(id);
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

  if (out.nodesAdded > 0) resume?.onImport(out.nodesAdded);
  let hasNodes = false;
  // 2. 策略组：有节点时「节点选择」= 自动选择 + 直连 + 全部节点；没有节点时只有直连，配置仍可应用。
  if (
    !(await run("groups", "创建策略组", async () => {
      const nodes = await nodesApi.list();
      hasNodes = nodes.some((n) => n.enabled);
      const auto = { type: "urltest" as const, members: [], filter: ".*", excludeFilter: AUTO_EXCLUDE };
      const candidates = matchedNodes(auto, nodes);
      const existing = new Set((await groupsApi.list()).map((g) => g.tag));
      const made: string[] = [];
      if (candidates.length && !existing.has(AUTO_GROUP)) {
        await groupsApi.create({ tag: AUTO_GROUP, ...auto, testUrl: TEST_URL, intervalSec: 600, toleranceMs: 120 });
        made.push(AUTO_GROUP);
      }
      if (!existing.has(MAIN_GROUP)) {
        await groupsApi.create({
          tag: MAIN_GROUP,
          type: "selector",
          members: candidates.length || existing.has(AUTO_GROUP) ? [AUTO_GROUP, "direct"] : ["direct"],
          filter: hasNodes ? ".*" : "",
          testUrl: TEST_URL,
          intervalSec: 600,
          toleranceMs: 120,
        });
        made.push(MAIN_GROUP);
      }
      if (hasNodes && !candidates.length && !existing.has(AUTO_GROUP)) return { status: "warn", detail: "无符合默认条件的节点，使用直连，请在策略组中手动选择" };
      return made.length ? { detail: made.join("、") } : { status: "skipped", detail: "已存在，保持不变" };
    }))
  )
    return out;

  // 规则集直连下载（地址是 jsdelivr 镜像，国内可直连）：不依赖节点可用，节点全挂时 sing-box 也能启动。
  const detour = "direct";
  const needSets = ["geosite-cn", "geoip-cn", "geosite-geolocation-!cn"];

  // 3. 规则集 + 路由规则：内网和 Tailscale 直连、国内直连，其余走「节点选择」（route.final）。
  // 规则按「特征」逐条比对：只补建缺失的向导默认规则，完整保留用户已有自定义规则；
  // 不能因为列表非空就跳过整组（上次可能在第一条规则成功后中断）。
  if (
    !(await run("rules", "分流规则", async () => {
      const have = new Set((await rulesetsApi.list()).map((r) => r.tag));
      for (const tag of needSets) {
        if (have.has(tag)) continue;
        const url = BUILTIN_RULESETS.find((b) => b.tag === tag)?.url;
        if (!url) throw new Error(`缺少内置规则集 ${tag}`);
        await rulesetsApi.create({ tag, url, format: "binary", updateIntervalHours: 24, detour });
      }
      const base = { logicalMode: "and" as const, conditions: [], invert: false, enabled: true };
      const existing = await rulesApi.list();
      const made: string[] = [];
      for (const w of missingDirectRules(existing)) {
        await rulesApi.create({ ...base, type: w.type, values: w.values, outbound: "direct", note: w.note });
        made.push(w.note);
      }
      return made.length
        ? { detail: made.join("、") }
        : { status: "skipped", detail: "已有路由规则，保持不变" };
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

  // 4. DNS：阿里（国内）+ Cloudflare（国外，独立直连）+ 223.5.5.5 作为 Bootstrap；按预设决定默认上游和分流。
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
      await add("cloudflare", "doh", "foreign", "https://cloudflare-dns.com/dns-query", "direct");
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
