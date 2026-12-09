"use client";

import { useMemo, useState } from "react";
import { Download, Eraser, Pause, Play } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { PageHeader } from "@/components/common/page-header";
import { LogViewer } from "@/components/common/log-viewer";
import { useLogStream } from "@/lib/ws/channels";
import { useGatewayAvailable } from "@/hooks/queries";
import { useLogStore } from "@/stores/log-store";
import { useHotkeys } from "@/hooks/use-hotkeys";
import { logLevelSchema, type LogLevel } from "@/schemas/monitor";
import { downloadText, formatDateTime } from "@/lib/utils";

const LEVEL_LABEL: Record<LogLevel, string> = { debug: "Debug", info: "Info", warn: "Warn", error: "Error" };

export function LogsPage() {
  const gateway = useGatewayAvailable();
  const paused = useLogStore((s) => s.paused.logs);
  const togglePaused = useLogStore((s) => s.togglePaused);
  const levels = useLogStore((s) => s.levels);
  const setLevels = useLogStore((s) => s.setLevels);
  const { items, buffered, clear } = useLogStream(paused);
  const [kw, setKw] = useState("");
  const [source, setSource] = useState("all");
  useHotkeys({ space: () => togglePaused("logs") });

  const lines = useMemo(
    () =>
      items.filter(
        (l) => levels.includes(l.level) && (source === "all" || l.source === source) && (!kw || l.message.toLowerCase().includes(kw.toLowerCase())),
      ),
    [items, levels, source, kw],
  );

  const download = () => {
    const text = [...lines].reverse().map((l) => `${new Date(l.time).toISOString()} ${l.level.toUpperCase().padEnd(5)} [${l.source}] ${l.message}`).join("\n");
    downloadText(`dockferry-logs-${formatDateTime(Date.now()).replace(/[: ]/g, "-")}.log`, text, "text/plain");
  };

  return (
    <>
      <PageHeader
        title="日志"
        description={gateway ? "sing-box 与 dockferry-core · 空格键暂停" : "面板服务日志 · 空格键暂停"}
        actions={
          <>
            <Button variant={paused ? "default" : "outline"} size="sm" onClick={() => togglePaused("logs")}>
              {paused ? <Play /> : <Pause />} {paused ? `继续${buffered ? `（${buffered}）` : ""}` : "暂停"}
            </Button>
            <Button variant="outline" size="sm" onClick={clear}><Eraser /> 清屏</Button>
            <Button variant="outline" size="sm" onClick={download} disabled={lines.length === 0}><Download /> 下载</Button>
          </>
        }
      />
      <div className="mb-6 flex flex-wrap items-center gap-3">
        <ToggleGroup type="multiple" variant="outline" size="sm" value={levels} onValueChange={(v) => setLevels(v as LogLevel[])}>
          {logLevelSchema.options.map((l) => <ToggleGroupItem key={l} value={l} className="px-3 font-mono text-xs">{LEVEL_LABEL[l]}</ToggleGroupItem>)}
        </ToggleGroup>
        <Select value={source} onValueChange={setSource}>
          <SelectTrigger size="sm"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="all">全部来源</SelectItem>
            {gateway && <SelectItem value="sing-box">sing-box</SelectItem>}
            <SelectItem value="core">dockferry-core</SelectItem>
          </SelectContent>
        </Select>
        <Input data-page-search value={kw} onChange={(e) => setKw(e.target.value)} placeholder="关键词（高亮显示）" className="w-full font-mono sm:w-72" />
        <span className="ml-auto font-mono text-xs text-muted-foreground">{lines.length} / {items.length} 行</span>
      </div>
      <LogViewer lines={lines} keyword={kw} />
    </>
  );
}
