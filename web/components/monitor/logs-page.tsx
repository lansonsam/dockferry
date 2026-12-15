"use client";

import { useMemo, useState } from "react";
import { useRouter, useSearchParams } from "next/navigation";
import { Activity, Download, Eraser, Globe, Pause, Play, ShieldAlert } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { PageHeader } from "@/components/common/page-header";
import { LogViewer } from "@/components/common/log-viewer";
import { DnsLogsPage } from "@/components/dns/logs-page";
import { useLogStream } from "@/lib/ws/channels";
import { useGatewayAvailable } from "@/hooks/queries";
import { useLogStore } from "@/stores/log-store";
import { useHotkeys } from "@/hooks/use-hotkeys";
import { KNOWN_LOG_SOURCES, logLevelSchema, type LogLevel } from "@/schemas/monitor";
import { downloadText, formatDateTime } from "@/lib/utils";

const LEVEL_LABEL: Record<LogLevel, string> = { debug: "Debug", info: "Info", warn: "Warn", error: "Error" };
const SOURCE_LABEL: Record<string, string> = {
  "sing-box": "sing-box 内核",
  core: "dockferry-core",
  access: "HTTP 访问日志",
  gateway: "容器网关",
  dns: "DNS 服务",
};

type LogTab = "all" | "access" | "dns";

export function LogsPage() {
  const gateway = useGatewayAvailable();
  const router = useRouter();
  const searchParams = useSearchParams();
  const rawTab = searchParams.get("tab");
  const activeTab: LogTab = rawTab === "access" ? "access" : rawTab === "dns" && gateway ? "dns" : "all";

  const paused = useLogStore((s) => s.paused.logs);
  const togglePaused = useLogStore((s) => s.togglePaused);
  const levels = useLogStore((s) => s.levels);
  const setLevels = useLogStore((s) => s.setLevels);
  const { items, buffered, clear } = useLogStream(paused);

  const [kw, setKw] = useState("");
  const [source, setSource] = useState("all");
  const [accessMethod, setAccessMethod] = useState("all");
  const [accessStatus, setAccessStatus] = useState("all");

  useHotkeys({
    space: () => {
      if (activeTab !== "dns") togglePaused("logs");
    },
  });

  const setTab = (next: string) => {
    const t = next === "access" || next === "dns" ? next : "all";
    router.replace(t === "all" ? "/monitor/logs" : `/monitor/logs?tab=${t}`, { scroll: false });
  };

  // 动态合并已知来源与日志中实际出现的其他来源
  const availableSources = useMemo(() => {
    const set = new Set<string>(KNOWN_LOG_SOURCES);
    for (const l of items) set.add(l.source);
    return [...set];
  }, [items]);

  // 全部日志视图（默认不隐藏任何源；支持按来源/级别/关键词筛选）
  const allLines = useMemo(
    () =>
      items.filter(
        (l) =>
          levels.includes(l.level) &&
          (source === "all" || l.source === source) &&
          (!kw || l.message.toLowerCase().includes(kw.toLowerCase()) || l.source.toLowerCase().includes(kw.toLowerCase())),
      ),
    [items, levels, source, kw],
  );

  // 访问日志专属视图（默认包含所有 GET 200 Debug + 写操作 Info + 4xx/5xx Warn/Error）
  const accessLines = useMemo(() => {
    const q = kw.trim().toLowerCase();
    return items.filter((l) => {
      if (l.source !== "access") return false;
      if (accessMethod !== "all" && !l.message.startsWith(accessMethod + " ")) return false;
      if (accessStatus !== "all") {
        const m = /^\S+\s+\S+\s+(\d{3})\b/.exec(l.message);
        const code = m ? Number(m[1]) : 0;
        if (accessStatus === "2xx" && !(code >= 200 && code < 300)) return false;
        if (accessStatus === "4xx" && !(code >= 400 && code < 500)) return false;
        if (accessStatus === "5xx" && code < 500) return false;
      }
      if (q && !l.message.toLowerCase().includes(q)) return false;
      return true;
    });
  }, [items, accessMethod, accessStatus, kw]);

  const counts = useMemo(() => {
    let errors = 0;
    let warns = 0;
    let access = 0;
    let singbox = 0;
    for (const l of items) {
      if (l.level === "error") errors++;
      if (l.level === "warn") warns++;
      if (l.source === "access") access++;
      if (l.source === "sing-box") singbox++;
    }
    return { errors, warns, access, singbox };
  }, [items]);

  const activeLines = activeTab === "access" ? accessLines : allLines;

  const download = () => {
    const text = [...activeLines]
      .reverse()
      .map((l) => `${new Date(l.time).toISOString()} ${l.level.toUpperCase().padEnd(5)} [${l.source}] ${l.message}`)
      .join("\n");
    const prefix = activeTab === "access" ? "dockferry-access" : "dockferry-logs";
    downloadText(`${prefix}-${formatDateTime(Date.now()).replace(/[: ]/g, "-")}.log`, text, "text/plain");
  };

  return (
    <>
      <PageHeader
        title="日志中心"
        description={
          gateway
            ? "sing-box 内核、dockferry-core、HTTP 访问、容器网关与 DNS 日志 · 点击任意行查看详情 · 空格暂停"
            : "面板服务与 HTTP 访问日志 · 点击任意行查看详情 · 空格暂停"
        }
        actions={
          activeTab !== "dns" && (
            <>
              <Button variant={paused ? "default" : "outline"} size="sm" onClick={() => togglePaused("logs")}>
                {paused ? <Play /> : <Pause />} {paused ? `继续${buffered ? `（${buffered}）` : ""}` : "暂停"}
              </Button>
              <Button variant="outline" size="sm" onClick={clear}><Eraser /> 清屏</Button>
              <Button variant="outline" size="sm" onClick={download} disabled={activeLines.length === 0}><Download /> 导出</Button>
            </>
          )
        }
      />

      <Tabs value={activeTab} onValueChange={setTab}>
        <div className="mb-5 flex flex-wrap items-center justify-between gap-3">
          <TabsList>
            <TabsTrigger value="all" className="gap-1.5">
              <Activity className="size-3.5" />
              全部日志
              <span className="font-mono text-xs text-muted-foreground">{items.length}</span>
            </TabsTrigger>
            <TabsTrigger value="access" className="gap-1.5">
              <ShieldAlert className="size-3.5" />
              访问日志
              <span className="font-mono text-xs text-muted-foreground">{counts.access}</span>
            </TabsTrigger>
            {gateway && (
              <TabsTrigger value="dns" className="gap-1.5">
                <Globe className="size-3.5" />
                DNS 查询日志
              </TabsTrigger>
            )}
          </TabsList>

          {activeTab !== "dns" && (
            <div className="flex flex-wrap items-center gap-1.5 text-xs">
              {counts.singbox > 0 && (
                <Badge variant="outline" className="font-mono">内核 {counts.singbox}</Badge>
              )}
              {counts.warns > 0 && (
                <Badge variant="outline" className="border-warning/40 font-mono text-warning">Warn {counts.warns}</Badge>
              )}
              {counts.errors > 0 && (
                <Badge variant="outline" className="border-destructive/40 font-mono text-destructive">Error {counts.errors}</Badge>
              )}
            </div>
          )}
        </div>

        <TabsContent value="all" className="mt-0">
          <div className="mb-4 flex flex-wrap items-center gap-3">
            <ToggleGroup type="multiple" variant="outline" size="sm" value={levels} onValueChange={(v) => setLevels(v as LogLevel[])}>
              {logLevelSchema.options.map((l) => (
                <ToggleGroupItem key={l} value={l} className="px-3 font-mono text-xs">{LEVEL_LABEL[l]}</ToggleGroupItem>
              ))}
            </ToggleGroup>
            <Select value={source} onValueChange={setSource}>
              <SelectTrigger size="sm"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value="all">全部来源</SelectItem>
                {availableSources.map((s) => (
                  <SelectItem key={s} value={s}>{SOURCE_LABEL[s] ?? s}</SelectItem>
                ))}
              </SelectContent>
            </Select>
            <Input
              data-page-search
              value={kw}
              onChange={(e) => setKw(e.target.value)}
              placeholder="搜索消息或来源（高亮显示）"
              className="w-full font-mono sm:w-72"
            />
            <span className="ml-auto font-mono text-xs text-muted-foreground">{allLines.length} / {items.length} 行</span>
          </div>
          <LogViewer
            lines={allLines}
            keyword={kw}
            emptyText={items.length > 0 ? "当前筛选条件下没有匹配的日志（尝试勾选 Debug 或切换全部来源）" : "等待日志…"}
          />
        </TabsContent>

        <TabsContent value="access" className="mt-0">
          <div className="mb-4 flex flex-wrap items-center gap-3">
            <Select value={accessMethod} onValueChange={setAccessMethod}>
              <SelectTrigger size="sm" className="w-32"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value="all">全部方法</SelectItem>
                <SelectItem value="GET">GET</SelectItem>
                <SelectItem value="POST">POST</SelectItem>
                <SelectItem value="PUT">PUT</SelectItem>
                <SelectItem value="PATCH">PATCH</SelectItem>
                <SelectItem value="DELETE">DELETE</SelectItem>
              </SelectContent>
            </Select>
            <ToggleGroup type="single" variant="outline" size="sm" value={accessStatus} onValueChange={(v) => v && setAccessStatus(v)}>
              <ToggleGroupItem value="all" className="px-2.5 text-xs">全部</ToggleGroupItem>
              <ToggleGroupItem value="2xx" className="px-2.5 font-mono text-xs">2xx</ToggleGroupItem>
              <ToggleGroupItem value="4xx" className="px-2.5 font-mono text-xs">4xx</ToggleGroupItem>
              <ToggleGroupItem value="5xx" className="px-2.5 font-mono text-xs">5xx</ToggleGroupItem>
            </ToggleGroup>
            <Input
              data-page-search
              value={kw}
              onChange={(e) => setKw(e.target.value)}
              placeholder="搜索路径 / IP / 模块"
              className="w-full font-mono sm:w-72"
            />
            <span className="ml-auto font-mono text-xs text-muted-foreground">{accessLines.length} 条访问记录</span>
          </div>
          <LogViewer
            lines={accessLines}
            keyword={kw}
            emptyText="暂无符合条件的 HTTP 访问日志（只记录路径、状态码、耗时与 IP，不记录敏感凭据）"
          />
        </TabsContent>

        {gateway && (
          <TabsContent value="dns" className="mt-0">
            <DnsLogsPage embedded />
          </TabsContent>
        )}
      </Tabs>
    </>
  );
}
