"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import Link from "next/link";
import {
  Background,
  BackgroundVariant,
  BaseEdge,
  ConnectionMode,
  Controls,
  EdgeLabelRenderer,
  Handle,
  MiniMap,
  Panel,
  Position,
  ReactFlow,
  ReactFlowProvider,
  getSmoothStepPath,
  useReactFlow,
  type Connection,
  type Edge,
  type EdgeChange,
  type EdgeProps,
  type Node,
  type NodeChange,
  type NodeProps,
} from "@xyflow/react";
import {
  AlertTriangle,
  Box,
  Cpu,
  ExternalLink,
  Globe,
  Info,
  LayoutGrid,
  Link2,
  Loader2,
  Network as NetworkIcon,
  RotateCw,
  Server,
  Unlink2,
  Wrench,
  X,
} from "lucide-react";
import { toast } from "sonner";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { Mono, SpeedText } from "@/components/common/format";
import { OutboundSelect } from "@/components/common/outbound-select";
import { cn, formatSpeed } from "@/lib/utils";
import type { Container, Network } from "@/schemas/container";

const POS_STORAGE_KEY = "dockferry:topology-pos:v1";
const GATEWAY_NODE_ID = "core-gateway";
const SWITCH_NODE_ID = "proxy-switch";
const ZONE_DIRECT_ID = "zone-direct-label";

type Point = { x: number; y: number };
type PosMap = Record<string, Point>;

type GatewayNodeData = {
  gatewayIp: string;
  networkOk: boolean;
  totalUp: number;
  totalDown: number;
  proxiedCount: number;
};

type SwitchNodeData = {
  network?: Network;
  proxiedCount: number;
  repairing: boolean;
  onRepair?: () => void;
};

type ContainerNodeData = {
  container: Container;
  highlighted: boolean;
  dimmed: boolean;
  onToggleProxy: (c: Container, enabled: boolean) => void;
  onChangeOutbound: (c: Container, outbound: string) => void;
  onInjectDns: (c: Container) => void;
  onRestart: (c: Container) => void;
  onOpenDetail: (c: Container) => void;
};

type ZoneLabelData = {
  count: number;
};

type ProxyEdgeData = {
  kind: "uplink" | "container";
  label?: string;
  speedBps?: number;
  container?: Container;
  onDisconnect?: (c: Container) => void;
};

function loadPositions(): PosMap {
  try {
    const raw = window.localStorage.getItem(POS_STORAGE_KEY);
    if (!raw) return {};
    const parsed = JSON.parse(raw);
    return parsed && typeof parsed === "object" ? (parsed as PosMap) : {};
  } catch {
    return {};
  }
}

function savePositions(map: PosMap) {
  try {
    window.localStorage.setItem(POS_STORAGE_KEY, JSON.stringify(map));
  } catch {
    /* ignore quota / private mode */
  }
}

function containerPosKey(name: string) {
  return `c:${name}`;
}

function ipOf(c: Container) {
  return c.networks.find((n) => n.proxy)?.ip ?? c.networks[0]?.ip ?? "—";
}

function shortImage(image: string) {
  const noDigest = image.split("@")[0];
  const parts = noDigest.split("/");
  return parts[parts.length - 1] || image;
}

/* ------------------------------------------------------------------ */
/* 自定义节点 1：核心网关（sing-box + DNS 前端）                        */
/* ------------------------------------------------------------------ */
function GatewayNode({ data }: NodeProps<Node<GatewayNodeData>>) {
  return (
    <div className="relative w-[300px] rounded-xl border-2 border-foreground/20 bg-card shadow-lg">
      <div className="flex items-center gap-2.5 border-b bg-muted/40 px-3.5 py-2.5">
        <div className="grid size-8 shrink-0 place-items-center rounded-lg bg-foreground text-background">
          <Cpu className="size-4" />
        </div>
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5">
            <span className="text-xs font-semibold tracking-tight">DockFerry Core</span>
            <span className={cn("size-2 rounded-full", data.networkOk ? "bg-emerald-500" : "bg-amber-500")} />
          </div>
          <p className="truncate font-mono text-[11px] text-muted-foreground">sing-box TPROXY · DNS {data.gatewayIp}:53</p>
        </div>
      </div>

      <div className="grid grid-cols-2 divide-x px-3 py-2 text-[11px]">
        <div className="pr-2">
          <span className="block text-muted-foreground">实时聚合速率</span>
          <div className="mt-0.5 flex items-center gap-2">
            <SpeedText bps={data.totalDown} direction="down" className="text-[11px]" />
            <SpeedText bps={data.totalUp} direction="up" className="text-[11px]" />
          </div>
        </div>
        <div className="pl-2.5">
          <span className="block text-muted-foreground">DNS 注入端口</span>
          <span className="mt-0.5 flex items-center gap-1 font-mono text-sky-600 dark:text-sky-400">
            <Globe className="size-3" /> 拖线到容器注入
          </span>
        </div>
      </div>

      {/* 底部左侧：数据面 TPROXY 端口（连向 dockferry-net 交换机） */}
      <Handle
        id="tproxy"
        type="source"
        position={Position.Bottom}
        style={{ left: "32%" }}
        className="!border-card !bg-foreground"
        title="TPROXY 透明代理通道"
      />
      {/* 底部右侧：DNS 注入端口（拖线到容器节点即可弹出 DNS 注入确认） */}
      <Handle
        id="dns"
        type="source"
        position={Position.Bottom}
        style={{ left: "74%" }}
        className="!border-card !bg-sky-500"
        title="DNS 注入端口：拖线到任意容器节点注入 DNS"
      />
    </div>
  );
}

/* ------------------------------------------------------------------ */
/* 自定义节点 2：dockferry-net 交换机 / 网桥                           */
/* ------------------------------------------------------------------ */
function SwitchNode({ data }: NodeProps<Node<SwitchNodeData>>) {
  const n = data.network;
  const status = n?.status ?? "ok";
  const nftOk = n ? n.nftables.filter((x) => x.ok).length : 0;
  const nftTotal = n?.nftables.length ?? 0;
  const ports = Math.max(8, Math.min(16, Math.max(data.proxiedCount + 2, 8)));

  return (
    <div
      className={cn(
        "relative w-[360px] rounded-xl border-2 bg-card shadow-lg transition-colors",
        status === "ok"
          ? "border-emerald-500/50"
          : status === "drift"
            ? "border-amber-500/70"
            : "border-destructive/70",
      )}
    >
      <Handle
        id="uplink"
        type="target"
        position={Position.Top}
        className="!border-card !bg-foreground"
        title="上联 DockFerry Core"
      />

      <div className="flex items-center gap-2.5 border-b bg-muted/40 px-3.5 py-2.5">
        <div
          className={cn(
            "grid size-8 shrink-0 place-items-center rounded-lg",
            status === "ok"
              ? "bg-emerald-500/15 text-emerald-600 dark:text-emerald-400"
              : status === "drift"
                ? "bg-amber-500/15 text-amber-600 dark:text-amber-400"
                : "bg-destructive/15 text-destructive",
          )}
        >
          <NetworkIcon className="size-4" />
        </div>
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5">
            <span className="truncate font-mono text-xs font-semibold">{n?.name ?? "dockferry-net"}</span>
            <Badge
              variant={status === "ok" ? "secondary" : "destructive"}
              className="h-4 px-1.5 text-[10px]"
            >
              {status === "ok" ? "正常" : status === "drift" ? "漂移" : "缺失"}
            </Badge>
          </div>
          <p className="truncate font-mono text-[11px] text-muted-foreground">
            {n ? `${n.subnet} · 网关 ${n.gateway} · ${n.driver}` : "正在读取网络状态…"}
          </p>
        </div>
        {status !== "ok" && data.onRepair && (
          <Button
            size="xs"
            variant="destructive"
            className="nodrag nopan shrink-0"
            disabled={data.repairing}
            onClick={data.onRepair}
          >
            {data.repairing ? <Loader2 className="size-3 animate-spin" /> : <Wrench className="size-3" />}
            {status === "missing" ? "创建" : "修复"}
          </Button>
        )}
      </div>

      {/* eNSP 交换机物理面板指示灯排 */}
      <div className="flex items-center justify-between gap-2 px-3.5 py-2.5 text-[11px]">
        <div className="flex items-center gap-1" title={`已接入 ${data.proxiedCount} 个容器`}>
          {Array.from({ length: ports }).map((_, idx) => {
            const lit = idx < data.proxiedCount;
            return (
              <span
                key={idx}
                className={cn(
                  "h-3 w-2.5 rounded-[2px] border",
                  lit
                    ? "border-emerald-500/60 bg-emerald-500/80 shadow-[0_0_6px_rgba(16,185,129,0.5)]"
                    : "border-border bg-muted/60",
                )}
              />
            );
          })}
        </div>
        <div className="flex items-center gap-2 font-mono text-muted-foreground">
          <span>成员 {data.proxiedCount}</span>
          {nftTotal > 0 && (
            <span className={cn(nftOk < nftTotal && "text-amber-500")}>
              nft {nftOk}/{nftTotal}
            </span>
          )}
        </div>
      </div>

      {status !== "ok" && n?.drift && n.drift.length > 0 && (
        <div className="flex items-center gap-1.5 border-t bg-destructive/5 px-3.5 py-1.5 text-[11px] text-destructive">
          <AlertTriangle className="size-3 shrink-0" />
          <span className="truncate">{n.drift[0]}</span>
        </div>
      )}

      <Handle
        id="port"
        type="source"
        position={Position.Bottom}
        className="!border-card !bg-emerald-500"
        title="交换机端口：拖线到未接入容器以加入代理网络"
      />
    </div>
  );
}

/* ------------------------------------------------------------------ */
/* 自定义节点 3：容器终端设备                                           */
/* ------------------------------------------------------------------ */
function ContainerNode({ data, selected }: NodeProps<Node<ContainerNodeData>>) {
  const { container: c, highlighted, dimmed, onToggleProxy, onChangeOutbound, onInjectDns, onRestart, onOpenDetail } = data;
  const isHost = c.networks.some((n) => n.name === "host");
  const running = c.state === "running";
  const canJoin = running && !isHost;

  const stateColor =
    c.state === "running"
      ? "bg-emerald-500"
      : c.state === "restarting"
        ? "bg-amber-500"
        : "bg-muted-foreground/50";

  return (
    <div
      className={cn(
        "group relative w-[238px] overflow-hidden rounded-xl border bg-card shadow-sm transition-all",
        c.proxied ? "border-emerald-500/40 shadow-md" : "border-dashed border-border/90 bg-card/90",
        selected && "ring-2 ring-foreground/40",
        highlighted && "ring-2 ring-sky-500 shadow-lg",
        dimmed && "opacity-30",
      )}
    >
      {/* 顶部设备状态条 */}
      <div
        className={cn(
          "h-1 w-full",
          c.proxied ? (running ? "bg-emerald-500" : "bg-amber-500") : "bg-muted",
        )}
      />

      {/* 顶部网络端口手柄（连向交换机） */}
      <Handle
        id="net"
        type="target"
        position={Position.Top}
        className={cn(
          "!border-card",
          c.proxied ? "!bg-emerald-500" : canJoin ? "!bg-muted-foreground" : "!bg-destructive/50",
        )}
        title={
          c.proxied
            ? "已连入代理网络"
            : canJoin
              ? "拖线到 dockferry-net 交换机即可接入代理"
              : isHost
                ? "host 网络模式不支持接入"
                : "容器未运行"
        }
      />

      {/* 右侧 DNS 接收手柄（可从 Core 网关 DNS 端口拖线到此触发 DNS 注入） */}
      <Handle
        id="dns"
        type="target"
        position={Position.Right}
        className="!border-card !bg-sky-500"
        title="DNS 端口：接收来自 Core 网关的 DNS 注入连线"
      />

      <div className="p-3">
        {/* 标题行 */}
        <div className="flex items-start gap-2">
          <div
            className={cn(
              "mt-0.5 grid size-7 shrink-0 place-items-center rounded-md",
              c.proxied ? "bg-emerald-500/12 text-emerald-600 dark:text-emerald-400" : "bg-muted text-muted-foreground",
            )}
          >
            {c.composeProject ? <Server className="size-3.5" /> : <Box className="size-3.5" />}
          </div>
          <button
            type="button"
            className="nodrag nopan min-w-0 flex-1 text-left hover:underline"
            onClick={() => onOpenDetail(c)}
            title={`${c.name} (${c.image}) — 点击查看详情`}
          >
            <div className="flex items-center gap-1.5">
              <span className={cn("size-1.5 shrink-0 rounded-full", stateColor)} />
              <span className="truncate text-xs font-semibold">{c.name}</span>
            </div>
            <div className="mt-0.5 truncate font-mono text-[10px] text-muted-foreground">
              {shortImage(c.image)}
            </div>
          </button>
          {c.composeProject && (
            <Badge variant="outline" className="h-4 shrink-0 px-1 text-[9px] font-normal">
              compose
            </Badge>
          )}
        </div>

        {/* IP 与实时速率 */}
        <div className="mt-2.5 flex items-center justify-between rounded-md bg-muted/40 px-2 py-1 text-[11px]">
          <Mono className="truncate text-muted-foreground">{ipOf(c)}</Mono>
          <SpeedText bps={c.downSpeed} direction="down" className="shrink-0 text-[11px]" />
        </div>

        {/* 出站选择（仅已代理容器展示） */}
        {c.proxied && (
          <div className="nodrag nopan mt-2">
            <OutboundSelect
              size="sm"
              allowRule
              allowBlock={false}
              value={c.outbound}
              onChange={(v) => onChangeOutbound(c, v)}
              className="h-7 w-full text-xs"
            />
          </div>
        )}

        {/* 底部快捷操作条 */}
        <div className="nodrag nopan mt-2.5 flex items-center justify-between gap-1 border-t pt-2">
          <Tooltip>
            <TooltipTrigger asChild>
              <span>
                <Button
                  size="xs"
                  variant={c.proxied ? "outline" : "default"}
                  className="h-6 px-2 text-[11px]"
                  disabled={!c.proxied && !canJoin}
                  onClick={() => onToggleProxy(c, !c.proxied)}
                >
                  {c.proxied ? <Unlink2 className="size-3" /> : <Link2 className="size-3" />}
                  {c.proxied ? "断开" : "接入"}
                </Button>
              </span>
            </TooltipTrigger>
            <TooltipContent>
              {c.proxied
                ? "从 dockferry-net 移出"
                : isHost
                  ? "host 网络模式不支持加入代理网络"
                  : !running
                    ? "容器未运行"
                    : "加入代理网络（也可直接拖线到交换机）"}
            </TooltipContent>
          </Tooltip>

          <div className="flex items-center gap-0.5">
            <Tooltip>
              <TooltipTrigger asChild>
                <Button
                  size="icon-xs"
                  variant="ghost"
                  className="size-6 text-sky-600 hover:bg-sky-500/10 hover:text-sky-600 dark:text-sky-400"
                  onClick={() => onInjectDns(c)}
                  aria-label="注入 DNS"
                >
                  <Globe className="size-3.5" />
                </Button>
              </TooltipTrigger>
              <TooltipContent>
                {c.composeProject ? "DNS 注入指引（Compose 容器）" : "重建并注入网关 DNS"}
              </TooltipContent>
            </Tooltip>

            <Tooltip>
              <TooltipTrigger asChild>
                <Button
                  size="icon-xs"
                  variant="ghost"
                  className="size-6"
                  onClick={() => onRestart(c)}
                  aria-label="重启容器"
                >
                  <RotateCw className="size-3" />
                </Button>
              </TooltipTrigger>
              <TooltipContent>重启容器</TooltipContent>
            </Tooltip>

            <Tooltip>
              <TooltipTrigger asChild>
                <Button
                  size="icon-xs"
                  variant="ghost"
                  className="size-6"
                  onClick={() => onOpenDetail(c)}
                  aria-label="容器详情"
                >
                  <Info className="size-3.5" />
                </Button>
              </TooltipTrigger>
              <TooltipContent>查看详情、连接与 DNS 日志</TooltipContent>
            </Tooltip>
          </div>
        </div>
      </div>
    </div>
  );
}

/* ------------------------------------------------------------------ */
/* 辅助标注节点：右侧未接入区域标题                                     */
/* ------------------------------------------------------------------ */
function ZoneLabelNode({ data }: NodeProps<Node<ZoneLabelData>>) {
  return (
    <div className="pointer-events-none flex items-center gap-2 rounded-lg border border-dashed bg-muted/40 px-3 py-1.5 text-xs text-muted-foreground">
      <span>未接入 / 直连容器（{data.count}）</span>
      <span className="text-[11px] opacity-80">· 拖线到交换机或拖入左侧接入</span>
    </div>
  );
}

/* ------------------------------------------------------------------ */
/* 自定义连线：支持速率标注与悬停/选中「断开」拔线                       */
/* ------------------------------------------------------------------ */
function TopologyEdge({
  id,
  sourceX,
  sourceY,
  targetX,
  targetY,
  sourcePosition,
  targetPosition,
  style,
  selected,
  data,
}: EdgeProps<Edge<ProxyEdgeData>>) {
  const [edgePath, labelX, labelY] = getSmoothStepPath({
    sourceX,
    sourceY,
    sourcePosition,
    targetX,
    targetY,
    targetPosition,
    borderRadius: 16,
  });

  const isContainer = data?.kind === "container" && data.container;
  const speed = data?.speedBps ?? 0;

  return (
    <>
      <BaseEdge id={id} path={edgePath} style={style} />
      <EdgeLabelRenderer>
        <div
          style={{
            position: "absolute",
            transform: `translate(-50%, -50%) translate(${labelX}px,${labelY}px)`,
            pointerEvents: "all",
          }}
          className="nodrag nopan group"
        >
          {data?.kind === "uplink" ? (
            <span className="rounded-full border bg-card/95 px-2 py-0.5 font-mono text-[10px] text-muted-foreground shadow-xs">
              {data.label}
            </span>
          ) : (
            <div
              className={cn(
                "flex items-center gap-1 rounded-full border bg-card/95 px-2 py-0.5 text-[10px] shadow-xs transition-all",
                selected ? "border-destructive/60 ring-1 ring-destructive/30" : "border-border",
              )}
            >
              <span className="max-w-20 truncate font-medium text-foreground/90">
                {data?.label === "rule" ? "规则" : data?.label === "direct" ? "直连" : data?.label}
              </span>
              {speed > 0 && (
                <span className="font-mono text-[10px] text-emerald-600 dark:text-emerald-400">
                  {formatSpeed(speed)}
                </span>
              )}
              {isContainer && data.onDisconnect && (
                <button
                  type="button"
                  title={`断开 ${data.container!.name} 与代理网络的连接`}
                  onClick={(e) => {
                    e.stopPropagation();
                    data.onDisconnect?.(data.container!);
                  }}
                  className="ml-0.5 grid size-4 place-items-center rounded-full text-muted-foreground transition-colors hover:bg-destructive hover:text-destructive-foreground"
                >
                  <X className="size-2.5" />
                </button>
              )}
            </div>
          )}
        </div>
      </EdgeLabelRenderer>
    </>
  );
}

const nodeTypes = {
  gateway: GatewayNode,
  switch: SwitchNode,
  container: ContainerNode,
  zoneLabel: ZoneLabelNode,
};

const edgeTypes = {
  topology: TopologyEdge,
};

/* ------------------------------------------------------------------ */
/* 自动三层布局计算                                                    */
/* ------------------------------------------------------------------ */
function computeAutoLayout(containers: Container[]): PosMap {
  const map: PosMap = {};
  const proxied = [...containers.filter((c) => c.proxied)].sort((a, b) =>
    (a.composeProject ?? "").localeCompare(b.composeProject ?? "") || a.name.localeCompare(b.name),
  );
  const direct = [...containers.filter((c) => !c.proxied)].sort((a, b) =>
    (a.composeProject ?? "").localeCompare(b.composeProject ?? "") || a.name.localeCompare(b.name),
  );

  const cols = Math.max(1, Math.min(4, proxied.length || 1));
  const cardW = 264;
  const cardH = 192;
  const proxiedSpanW = cols * cardW;
  const centerX = Math.max(360, proxiedSpanW / 2 + 40);

  map[GATEWAY_NODE_ID] = { x: centerX - 150, y: 24 };
  map[SWITCH_NODE_ID] = { x: centerX - 180, y: 196 };

  const startX = centerX - (cols * cardW - 26) / 2;
  proxied.forEach((c, idx) => {
    const col = idx % cols;
    const row = Math.floor(idx / cols);
    map[containerPosKey(c.name)] = {
      x: startX + col * cardW,
      y: 392 + row * cardH,
    };
  });

  const directStartX = Math.max(centerX + 260, startX + cols * cardW + 90);
  map[ZONE_DIRECT_ID] = { x: directStartX, y: 196 };
  const directCols = direct.length > 6 ? 2 : 1;
  direct.forEach((c, idx) => {
    const col = idx % directCols;
    const row = Math.floor(idx / directCols);
    map[containerPosKey(c.name)] = {
      x: directStartX + col * cardW,
      y: 252 + row * 158,
    };
  });

  return map;
}

/* ------------------------------------------------------------------ */
/* 画布内部实现                                                        */
/* ------------------------------------------------------------------ */
type CanvasProps = {
  containers: Container[];
  network?: Network;
  searchQuery?: string;
  onlyProxied?: boolean;
  compact?: boolean;
  repairing?: boolean;
  onRepairNetwork?: () => void;
  onToggleProxy: (c: Container, enabled: boolean) => void;
  onChangeOutbound: (c: Container, outbound: string) => void;
  onInjectDns: (c: Container) => void;
  onRestart: (c: Container) => void;
  onOpenDetail: (c: Container) => void;
};

function TopologyCanvasInner({
  containers,
  network,
  searchQuery = "",
  onlyProxied = false,
  compact = false,
  repairing = false,
  onRepairNetwork,
  onToggleProxy,
  onChangeOutbound,
  onInjectDns,
  onRestart,
  onOpenDetail,
}: CanvasProps) {
  const { fitView } = useReactFlow();
  const [savedPos, setSavedPos] = useState<PosMap>(() => (typeof window === "undefined" ? {} : loadPositions()));
  // 选中的连线（受控 edges 需要自己记录：@xyflow 在受控模式下不会替我们保存选择，键盘 Delete 只读取已选边）
  const [selectedEdgeIds, setSelectedEdgeIds] = useState<Set<string>>(new Set());
  const didFit = useRef(false);

  const visible = useMemo(
    () => (onlyProxied ? containers.filter((c) => c.proxied) : containers),
    [containers, onlyProxied],
  );
  const autoLayout = useMemo(() => computeAutoLayout(visible), [visible]);
  const kw = searchQuery.trim().toLowerCase();

  // 合并「用户手工拖过的位置」和「自动布局」，确保容器列表轮询刷新时节点不抖动
  const posOf = useCallback(
    (key: string) => savedPos[key] ?? autoLayout[key] ?? { x: 0, y: 0 },
    [savedPos, autoLayout],
  );

  const proxiedContainers = useMemo(() => visible.filter((c) => c.proxied), [visible]);
  const directContainers = useMemo(() => visible.filter((c) => !c.proxied), [visible]);
  const totalUp = useMemo(() => proxiedContainers.reduce((s, c) => s + c.upSpeed, 0), [proxiedContainers]);
  const totalDown = useMemo(() => proxiedContainers.reduce((s, c) => s + c.downSpeed, 0), [proxiedContainers]);

  const byNodeId = useMemo(() => new Map(visible.map((c) => [`container:${c.id}`, c])), [visible]);

  const nodes = useMemo<Node[]>(() => {
    const list: Node[] = [
      {
        id: GATEWAY_NODE_ID,
        type: "gateway",
        position: posOf(GATEWAY_NODE_ID),
        data: {
          gatewayIp: network?.gateway ?? "172.30.0.1",
          networkOk: (network?.status ?? "ok") === "ok",
          totalUp,
          totalDown,
          proxiedCount: proxiedContainers.length,
        } satisfies GatewayNodeData,
      },
      {
        id: SWITCH_NODE_ID,
        type: "switch",
        position: posOf(SWITCH_NODE_ID),
        data: {
          network,
          proxiedCount: proxiedContainers.length,
          repairing,
          onRepair: onRepairNetwork,
        } satisfies SwitchNodeData,
      },
    ];

    if (!onlyProxied && directContainers.length > 0) {
      list.push({
        id: ZONE_DIRECT_ID,
        type: "zoneLabel",
        position: posOf(ZONE_DIRECT_ID),
        draggable: false,
        selectable: false,
        data: { count: directContainers.length } satisfies ZoneLabelData,
      });
    }

    for (const c of visible) {
      const matched = !kw || c.name.toLowerCase().includes(kw) || c.image.toLowerCase().includes(kw) || ipOf(c).includes(kw);
      list.push({
        id: `container:${c.id}`,
        type: "container",
        position: posOf(containerPosKey(c.name)),
        data: {
          container: c,
          highlighted: !!kw && matched,
          dimmed: !!kw && !matched,
          onToggleProxy,
          onChangeOutbound,
          onInjectDns,
          onRestart,
          onOpenDetail,
        } satisfies ContainerNodeData,
      });
    }
    return list;
  }, [
    posOf,
    network,
    totalUp,
    totalDown,
    proxiedContainers.length,
    directContainers.length,
    onlyProxied,
    repairing,
    onRepairNetwork,
    visible,
    kw,
    onToggleProxy,
    onChangeOutbound,
    onInjectDns,
    onRestart,
    onOpenDetail,
  ]);

  const edges = useMemo<Edge<ProxyEdgeData>[]>(() => {
    const out: Edge<ProxyEdgeData>[] = [
      {
        id: "edge-uplink",
        source: GATEWAY_NODE_ID,
        sourceHandle: "tproxy",
        target: SWITCH_NODE_ID,
        targetHandle: "uplink",
        type: "topology",
        animated: totalDown + totalUp > 0,
        selectable: false,
        style: { stroke: "var(--foreground)", strokeWidth: 2, opacity: 0.55 },
        data: { kind: "uplink", label: "TPROXY · 53/DNS" },
      },
    ];

    for (const c of proxiedContainers) {
      const active = c.upSpeed + c.downSpeed > 0;
      out.push({
        id: `edge-c-${c.id}`,
        source: SWITCH_NODE_ID,
        sourceHandle: "port",
        target: `container:${c.id}`,
        targetHandle: "net",
        type: "topology",
        animated: active,
        selected: selectedEdgeIds.has(`edge-c-${c.id}`),
        style: {
          stroke: active ? "#10b981" : "var(--muted-foreground)",
          strokeWidth: active ? 2.2 : 1.5,
          opacity: active ? 0.9 : 0.65,
        },
        data: {
          kind: "container",
          label: c.outbound,
          speedBps: c.downSpeed,
          container: c,
          onDisconnect: (target) => onToggleProxy(target, false),
        },
      });
    }
    return out;
  }, [proxiedContainers, totalDown, totalUp, onToggleProxy, selectedEdgeIds]);

  // 受控 edges 需要自己维护选择：记录 select 变化，让键盘 Delete / Backspace 能读取已选边并触发 onEdgesDelete。
  const onEdgesChange = useCallback((changes: EdgeChange[]) => {
    setSelectedEdgeIds((prev) => {
      let next: Set<string> | null = null;
      for (const ch of changes) {
        if (ch.type !== "select") continue;
        if (!next) next = new Set(prev);
        if (ch.selected) next.add(ch.id);
        else next.delete(ch.id);
      }
      return next ?? prev;
    });
  }, []);

  useEffect(() => {
    if (didFit.current || visible.length === 0) return;
    didFit.current = true;
    const t = window.setTimeout(() => void fitView({ padding: 0.16, duration: 250 }), 60);
    return () => window.clearTimeout(t);
  }, [visible.length, fitView]);

  const onNodesChange = useCallback(
    (changes: NodeChange[]) => {
      let updated: PosMap | null = null;
      for (const ch of changes) {
        if (ch.type === "position" && ch.position) {
          const c = byNodeId.get(ch.id);
          const key = c ? containerPosKey(c.name) : ch.id;
          if (!updated) updated = { ...savedPos };
          updated[key] = ch.position;
        }
      }
      if (updated) {
        setSavedPos(updated);
      }
    },
    [byNodeId, savedPos],
  );

  const onNodeDragStop = useCallback(
    (_event: unknown, node: Node) => {
      const c = byNodeId.get(node.id);
      const next: PosMap = { ...savedPos };
      if (c) {
        next[containerPosKey(c.name)] = node.position;
        // 直观手势：把未接入的容器直接拖到交换机附近 → 自动加入代理网络
        if (!c.proxied) {
          const sw = posOf(SWITCH_NODE_ID);
          const dx = node.position.x + 119 - (sw.x + 180);
          const dy = node.position.y + 70 - (sw.y + 60);
          if (Math.hypot(dx, dy) < 190) {
            const isHost = c.networks.some((n) => n.name === "host");
            if (isHost) {
              toast.error(`${c.name} 使用 host 网络模式，无法加入代理网络`);
            } else if (c.state !== "running") {
              toast.error(`${c.name} 未运行，无法加入代理网络`);
            } else {
              // 清理它的旧位置，让它重新落位到代理区
              delete next[containerPosKey(c.name)];
              onToggleProxy(c, true);
            }
          }
        }
      } else {
        next[node.id] = node.position;
      }
      setSavedPos(next);
      savePositions(next);
    },
    [byNodeId, savedPos, posOf, onToggleProxy],
  );

  // eNSP 核心交互：拉线接入代理网络 / 从 Core DNS 口拉线注入 DNS
  const onConnect = useCallback(
    (conn: Connection) => {
      const { source, target, sourceHandle, targetHandle } = conn;
      if (!source || !target || source === target) return;

      const cSource = byNodeId.get(source);
      const cTarget = byNodeId.get(target);
      const container = cSource ?? cTarget;
      const otherId = cSource ? target : source;
      if (!container) return;

      // 1. 仅 Core 网关的 DNS 口触发 DNS 注入确认；TPROXY 口只是数据面通道，不弹窗。
      const isDnsWire = otherId === GATEWAY_NODE_ID && (sourceHandle === "dns" || targetHandle === "dns");
      if (isDnsWire) {
        onInjectDns(container);
        return;
      }

      // 2. 容器 ↔ 交换机连线 → 加入代理网络
      if (otherId === SWITCH_NODE_ID) {
        if (container.proxied) {
          toast.info(`${container.name} 已在代理网络中`);
          return;
        }
        if (container.networks.some((n) => n.name === "host")) {
          toast.error(`${container.name} 使用 host 网络模式，无法加入代理网络`);
          return;
        }
        if (container.state !== "running") {
          toast.error(`${container.name} 未运行，无法加入代理网络`);
          return;
        }
        // 加入后清除在「直连区」的手工位置，自动归位到代理区下方
        const next = { ...savedPos };
        delete next[containerPosKey(container.name)];
        setSavedPos(next);
        savePositions(next);
        onToggleProxy(container, true);
      }
    },
    [byNodeId, onInjectDns, onToggleProxy, savedPos],
  );

  // 选中连线按 Delete / Backspace 拔线断开
  const onEdgesDelete = useCallback(
    (deleted: Edge[]) => {
      setSelectedEdgeIds((prev) => {
        const next = new Set(prev);
        for (const e of deleted) next.delete(e.id);
        return next;
      });
      for (const e of deleted) {
        const d = e.data as ProxyEdgeData | undefined;
        if (d?.kind === "container" && d.container && d.container.proxied) {
          onToggleProxy(d.container, false);
        }
      }
    },
    [onToggleProxy],
  );

  const resetLayout = () => {
    setSavedPos({});
    savePositions({});
    window.setTimeout(() => void fitView({ padding: 0.16, duration: 300 }), 40);
  };

  return (
    <div
      className={cn(
        "df-topology relative w-full overflow-hidden rounded-xl border bg-background/60",
        compact ? "h-[440px]" : "h-[calc(100vh-14.5rem)] min-h-[560px]",
      )}
    >
      <ReactFlow
        nodes={nodes}
        edges={edges}
        nodeTypes={nodeTypes}
        edgeTypes={edgeTypes}
        connectionMode={ConnectionMode.Loose}
        onNodesChange={onNodesChange}
        onNodeDragStop={onNodeDragStop}
        onConnect={onConnect}
        onEdgesChange={onEdgesChange}
        onEdgesDelete={onEdgesDelete}
        deleteKeyCode={["Backspace", "Delete"]}
        minZoom={0.35}
        maxZoom={1.6}
        fitView
        fitViewOptions={{ padding: 0.16 }}
        proOptions={{ hideAttribution: true }}
      >
        <Background variant={BackgroundVariant.Dots} gap={20} size={1.2} color="var(--border)" />
        <Controls showInteractive={false} />
        {!compact && (
          <MiniMap
            pannable
            zoomable
            nodeStrokeWidth={2}
            nodeColor={(n) => {
              if (n.type === "gateway") return "var(--foreground)";
              if (n.type === "switch") return "#10b981";
              if (n.type === "container") {
                const d = n.data as ContainerNodeData;
                return d.container.proxied ? "#10b981" : "var(--muted-foreground)";
              }
              return "transparent";
            }}
          />
        )}

        {/* 顶部悬浮操作指引与整理工具条 */}
        <Panel position="top-left" className="m-3">
          <div className="flex flex-wrap items-center gap-2 rounded-lg border bg-card/90 px-3 py-1.5 text-[11px] text-muted-foreground shadow-sm backdrop-blur-md">
            <span className="inline-flex items-center gap-1">
              <span className="size-2 rounded-full bg-emerald-500" />
              拖线到交换机接入代理
            </span>
            <span className="opacity-40">·</span>
            <span className="inline-flex items-center gap-1">
              <span className="size-2 rounded-full bg-sky-500" />
              从 DNS 口拖线或点 <Globe className="inline size-3 text-sky-500" /> 注入 DNS
            </span>
            <span className="hidden opacity-40 sm:inline">·</span>
            <span className="hidden sm:inline">点连线 × 或 Delete 断开</span>
          </div>
        </Panel>

        <Panel position="top-right" className="m-3 flex items-center gap-2">
          <Button size="xs" variant="outline" className="bg-card/90 backdrop-blur-md" onClick={resetLayout}>
            <LayoutGrid className="size-3.5" /> 自动整理
          </Button>
          {compact && (
            <Button asChild size="xs" variant="outline" className="bg-card/90 backdrop-blur-md">
              <Link href="/containers">
                <ExternalLink className="size-3.5" /> 全屏拓扑
              </Link>
            </Button>
          )}
        </Panel>
      </ReactFlow>
    </div>
  );
}

export function TopologyCanvas(props: CanvasProps) {
  return (
    <ReactFlowProvider>
      <TopologyCanvasInner {...props} />
    </ReactFlowProvider>
  );
}
