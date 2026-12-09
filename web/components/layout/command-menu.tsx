"use client";

import { useRouter } from "next/navigation";
import { useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Boxes, Gauge, Globe, RefreshCw, Route, Zap, ArrowRightLeft } from "lucide-react";
import {
  Command,
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
  CommandShortcut,
} from "@/components/ui/command";
import { useUiStore } from "@/stores/ui-store";
import { useContainers, useFeatures, useGatewayAvailable, useNodes } from "@/hooks/queries";
import { useHotkeys } from "@/hooks/use-hotkeys";
import { nodesApi } from "@/lib/api/proxies";
import { configApi, overviewApi } from "@/lib/api/system";
import { qk } from "@/lib/query-keys";
import type { ProxyMode } from "@/schemas/common";
import { CountryFlag } from "@/components/common/country-flag";
import { usePendingStore } from "@/stores/pending-store";
import { availableNav } from "./nav";

export function CommandMenu() {
  const gateway = useGatewayAvailable();
  return gateway ? <GatewayCommands /> : <PanelCommands />;
}

function PanelCommands() {
  const router = useRouter();
  const features = useFeatures();
  const open = useUiStore((s) => s.commandOpen);
  const setOpen = useUiStore((s) => s.setCommandOpen);
  useHotkeys({ "mod+k": () => setOpen(!useUiStore.getState().commandOpen) });
  return (
    <CommandDialog open={open} onOpenChange={setOpen} title="命令面板" description="跳转到已接入的页面">
      <Command>
        <CommandInput placeholder="输入页面名称…" />
        <CommandList>
          <CommandEmpty>没有匹配的结果</CommandEmpty>
          {availableNav(false, features).map((group) => (
            <CommandGroup key={group.label ?? "概览"} heading={group.label ?? "概览"}>
              {group.items.map((item) => (
                <CommandItem key={item.href} onSelect={() => { setOpen(false); router.push(item.href); }}>
                  <item.icon /> {item.title}
                </CommandItem>
              ))}
            </CommandGroup>
          ))}
        </CommandList>
      </Command>
    </CommandDialog>
  );
}

function GatewayCommands() {
  const router = useRouter();
  const qc = useQueryClient();
  const open = useUiStore((s) => s.commandOpen);
  const setOpen = useUiStore((s) => s.setCommandOpen);
  const { data: nodes } = useNodes();
  const { data: containers } = useContainers(false);

  const go = (href: string) => {
    setOpen(false);
    router.push(href);
  };

  useHotkeys({
    "mod+k": () => setOpen(!useUiStore.getState().commandOpen),
    "g d": () => router.push("/"),
    "g c": () => router.push("/containers"),
    "g l": () => router.push("/monitor/logs"),
    "g n": () => router.push("/proxies/nodes"),
    "g r": () => router.push("/proxies/rules"),
    "/": () => {
      const el = document.querySelector<HTMLInputElement>("[data-page-search]");
      el?.focus();
    },
  });

  const run = (label: string, fn: () => Promise<unknown>) => {
    setOpen(false);
    toast.promise(fn(), { loading: `${label}…`, success: `${label}完成`, error: (e: Error) => e.message });
  };

  const setMode = (mode: ProxyMode, label: string) =>
    run(`切换到${label}模式`, async () => {
      await overviewApi.setMode(mode);
      await qc.invalidateQueries({ queryKey: qk.overview() });
      await qc.invalidateQueries({ queryKey: qk.settings() });
      await qc.invalidateQueries({ queryKey: qk.egress() });
    });

  return (
    <CommandDialog open={open} onOpenChange={setOpen} title="命令面板" description="跳转页面、搜索节点 / 容器、快速操作">
      <Command>
      <CommandInput placeholder="输入页面、节点、容器或命令…" />
      <CommandList>
        <CommandEmpty>没有匹配的结果</CommandEmpty>
        <CommandGroup heading="快速操作">
          <CommandItem
            onSelect={() =>
              run("批量测速", async () => {
                const ids = (nodes ?? []).filter((n) => n.enabled).map((n) => n.id);
                await nodesApi.delay(ids);
                await qc.invalidateQueries({ queryKey: qk.nodes.all });
              })
            }
          >
            <Zap /> 测速全部节点
          </CommandItem>
          <CommandItem onSelect={() => setMode("rule", "规则")}>
            <Route /> 切换到规则模式
          </CommandItem>
          <CommandItem onSelect={() => setMode("global", "全局")}>
            <Globe /> 切换到全局模式
          </CommandItem>
          <CommandItem onSelect={() => setMode("direct", "直连")}>
            <ArrowRightLeft /> 切换到直连模式
          </CommandItem>
          <CommandItem
            onSelect={() =>
              run("重载配置", async () => {
                const p = await configApi.pending();
                if (p.changes.length) {
                  await configApi.apply();
                  await qc.invalidateQueries();
                } else {
                  await new Promise((r) => setTimeout(r, 500));
                }
              })
            }
          >
            <RefreshCw /> 重载配置
          </CommandItem>
          <CommandItem onSelect={() => (setOpen(false), usePendingStore.getState().setDiffOpen(true))}>
            <RefreshCw /> 查看待应用改动
          </CommandItem>
        </CommandGroup>
        <CommandSeparator />
        {availableNav(true).map((g, i) => (
          <CommandGroup key={i} heading={g.label ?? "概览"}>
            {g.items.map((item) => (
              <CommandItem key={item.href} value={`${item.title} ${item.keywords ?? ""}`} onSelect={() => go(item.href)}>
                <item.icon /> {item.title}
                {item.href === "/" && <CommandShortcut>G D</CommandShortcut>}
                {item.href === "/containers" && <CommandShortcut>G C</CommandShortcut>}
                {item.href === "/monitor/logs" && <CommandShortcut>G L</CommandShortcut>}
              </CommandItem>
            ))}
          </CommandGroup>
        ))}
        <CommandSeparator />
        <CommandGroup heading="节点">
          {(nodes ?? []).map((n) => (
            <CommandItem key={n.id} value={`node ${n.name} ${n.server} ${n.protocol}`} onSelect={() => go(`/proxies/nodes?q=${encodeURIComponent(n.name)}`)}>
              <CountryFlag code={n.region} /> {n.name}
              <CommandShortcut>{n.protocol}</CommandShortcut>
            </CommandItem>
          ))}
        </CommandGroup>
        <CommandGroup heading="容器">
          {(containers ?? []).map((c) => (
            <CommandItem key={c.id} value={`container ${c.name} ${c.image}`} onSelect={() => go(`/containers?open=${c.id}`)}>
              <Boxes /> {c.name}
              <CommandShortcut>{c.proxied ? "走代理" : "直连"}</CommandShortcut>
            </CommandItem>
          ))}
        </CommandGroup>
        <CommandGroup heading="域名">
          <CommandItem value="domain dns 查询日志 搜索域名" onSelect={() => go("/dns/logs")}>
            <Gauge /> 在 DNS 查询日志中搜索域名
          </CommandItem>
          <CommandItem value="domain rule test 规则测试" onSelect={() => go("/proxies/rules#tester")}>
            <Route /> 用规则测试器检查域名走向
          </CommandItem>
        </CommandGroup>
      </CommandList>
      </Command>
    </CommandDialog>
  );
}
