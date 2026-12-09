"use client";

import { usePathname } from "next/navigation";
import { useTheme } from "next-themes";
import { Laptop, Moon, Search, Sun } from "lucide-react";
import { SidebarTrigger } from "@/components/ui/sidebar";
import { Separator } from "@/components/ui/separator";
import { Button } from "@/components/ui/button";
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { StatusBadge } from "@/components/common/status-badge";
import { useEgress, useFeatures, useGatewayAvailable, useOverview } from "@/hooks/queries";
import { useUiStore } from "@/stores/ui-store";
import { CountryFlag } from "@/components/common/country-flag";
import { formatDuration } from "@/lib/utils";
import { findNav } from "./nav";

function CoreStatus() {
  const { data, isError } = useOverview();
  const ws = useUiStore((s) => s.wsStatus);
  const panel = data && "panel" in data ? data.panel : null;
  const core = data && "core" in data ? data.core : null;
  const status = isError || (core && !core.running) ? "error" : ws === "reconnecting" ? "warning" : data ? "running" : "idle";
  const label = isError ? "无法连接" : ws === "reconnecting" ? "重连中" : panel ? "面板在线" : core ? (core.running ? "运行中" : "已停止") : "检测中";
  const detail = panel ? `Go 后端 v${panel.version}` : core ? `sing-box ${core.version} · 已运行 ${formatDuration(core.uptimeSec)}` : "正在获取服务状态";
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span className="cursor-default">
          <StatusBadge status={status} label={label} />
        </span>
      </TooltipTrigger>
      <TooltipContent>
        {detail}
      </TooltipContent>
    </Tooltip>
  );
}

function EgressIp() {
  const { data } = useEgress();
  const e = data?.proxy ?? data?.direct;
  if (!data || !e) return null;
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span className="hidden cursor-default items-center gap-1.5 text-xs text-muted-foreground md:inline-flex">
          出口 <CountryFlag code={e.countryCode} />
          <span className="font-mono text-foreground tabular-nums">{e.ip}</span>
        </span>
      </TooltipTrigger>
      <TooltipContent>
        <div className="space-y-0.5 font-mono text-xs">
          <div>代理：{data.proxy ? `${data.proxy.ip} · ${data.proxy.country}` : "—（直连模式）"}</div>
          <div>直连：{data.direct ? `${data.direct.ip} · ${data.direct.country}` : "—（查询失败）"}</div>
        </div>
      </TooltipContent>
    </Tooltip>
  );
}

function ThemeToggle() {
  const { theme, setTheme } = useTheme();
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon-sm" aria-label="切换主题">
          {/* 用 CSS 切换图标，避免服务端/客户端渲染不一致 */}
          <Sun className="dark:hidden" />
          <Moon className="hidden dark:block" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuRadioGroup value={theme} onValueChange={setTheme}>
          <DropdownMenuRadioItem value="dark">
            <Moon /> 暗色
          </DropdownMenuRadioItem>
          <DropdownMenuRadioItem value="light">
            <Sun /> 亮色
          </DropdownMenuRadioItem>
          <DropdownMenuRadioItem value="system">
            <Laptop /> 跟随系统
          </DropdownMenuRadioItem>
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

export function Topbar() {
  const pathname = usePathname();
  const gateway = useGatewayAvailable();
  const features = useFeatures();
  const nav = findNav(pathname);
  const setCommandOpen = useUiStore((s) => s.setCommandOpen);

  return (
    <header className="sticky top-0 z-30 flex h-14 shrink-0 items-center gap-3 border-b bg-background/85 px-4 backdrop-blur md:px-6">
      <SidebarTrigger className="-ml-1" />
      <Separator orientation="vertical" className="mr-1 data-[orientation=vertical]:h-4" />
      <Breadcrumb className="min-w-0">
        <BreadcrumbList className="flex-nowrap">
          {nav?.group && (
            <>
              <BreadcrumbItem className="hidden sm:inline-flex">{nav.group}</BreadcrumbItem>
              <BreadcrumbSeparator className="hidden sm:inline-flex" />
            </>
          )}
          <BreadcrumbItem>
            <BreadcrumbPage className="truncate">{nav?.title ?? "DockFerry"}</BreadcrumbPage>
          </BreadcrumbItem>
        </BreadcrumbList>
      </Breadcrumb>
      <div className="ml-auto flex items-center gap-2 md:gap-4">
        <CoreStatus />
        {(gateway || features.has("proxies")) && <EgressIp />}
        <Button
          variant="outline"
          size="sm"
          className="gap-2 text-muted-foreground"
          onClick={() => setCommandOpen(true)}
        >
          <Search />
          <span className="hidden lg:inline">搜索或跳转…</span>
          <kbd className="hidden rounded border bg-muted px-1 font-mono text-xs sm:inline">⌘K</kbd>
        </Button>
        <ThemeToggle />
      </div>
    </header>
  );
}
