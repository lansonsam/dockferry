"use client";

import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Check, Copy, Globe, Loader2, LogIn, ShieldAlert, Terminal } from "lucide-react";
import { useState } from "react";
import { toast } from "sonner";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Mono } from "@/components/common/format";
import { containersApi } from "@/lib/api/containers";
import { qk } from "@/lib/query-keys";
import type { Container } from "@/schemas/container";

type Props = {
  container: Container | null;
  gateway?: string;
  networkName?: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onSuccess?: (newId: string) => void;
  onJoinProxy?: (c: Container) => void;
};

/**
 * 容器 DNS 注入对话框（画布与容器详情抽屉共用）。
 * - 非 Compose 且已加入代理网络的容器：支持一键按原配置重建并把 Docker DNS 指向网关（失败尝试回滚）。
 * - Compose 管理容器：提供可直接复制的 dns YAML 片段和对照验证命令（避免重建后被 compose up 覆盖）。
 * - 未加入代理网络 / host 模式：明确提示前置条件。
 */
export function DnsInjectDialog({
  container,
  gateway = "172.30.0.1",
  networkName = "dockferry-net",
  open,
  onOpenChange,
  onSuccess,
  onJoinProxy,
}: Props) {
  const qc = useQueryClient();
  const [copied, setCopied] = useState<"yaml" | "cmd" | null>(null);

  const inject = useMutation({
    mutationFn: (id: string) => containersApi.injectDns(id),
    onSuccess: (res) => {
      toast.success(`${container?.name ?? "容器"} 已重建并注入 DNS（${gateway}）`, {
        description: "已核对卷名、挂载选项和网关解析，请检查应用数据",
      });

      onOpenChange(false);
      onSuccess?.(res.id);
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: qk.containers.all });
      void qc.invalidateQueries({ queryKey: qk.network.get() });
    },
    onError: (e: Error) => {
      toast.error(e.message);
    },
  });

  if (!container) return null;

  const isHost = container.networks.some((n) => n.name === "host");
  const isCompose = !!container.composeProject;
  // Compose 服务名以标签为准：项目生成的容器名（如 app-web-1）不是服务键。
  const composeService = container.labels["com.docker.compose.service"] ?? "";
  const composeSnippet = `services:\n  ${composeService || container.name}:\n    dns:\n      - ${gateway}`;
  const testSnippet = `docker exec ${container.name} nslookup example.org\ndocker exec ${container.name} nslookup example.com ${gateway}`;

  const copy = async (text: string, tag: "yaml" | "cmd") => {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(tag);
      setTimeout(() => setCopied((cur) => (cur === tag ? null : cur)), 1800);
    } catch {
      toast.error("复制失败，请手动选中复制");
    }
  };

  return (
    <Dialog open={open} onOpenChange={(v) => !inject.isPending && onOpenChange(v)}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <Globe className="size-4 text-sky-500" />
            为「{container.name}」注入 DNS
          </DialogTitle>
          <DialogDescription>
            将容器的 Docker DNS 显式指向代理网络网关 <Mono>{gateway}</Mono>，让所有解析直接走 DockFerry DNS 前端。
          </DialogDescription>
        </DialogHeader>

        {isHost ? (
          <Alert variant="destructive">
            <ShieldAlert />
            <AlertTitle>host 网络模式不支持注入 DNS</AlertTitle>
            <AlertDescription>
              该容器共享宿主机网络栈，无法接入 {networkName}，也不会使用代理网络网关作为 DNS。
            </AlertDescription>
          </Alert>
        ) : isCompose ? (
          <div className="space-y-3 text-xs leading-relaxed text-muted-foreground">
            <Alert>
              <Terminal />
              <AlertTitle>Compose 管理的容器（项目：{container.composeProject}）</AlertTitle>
              <AlertDescription>
                Docker 不支持运行时修改 DNS；若由面板直接重建，下次执行 <Mono>docker compose up</Mono> 会被覆盖回旧配置。请在 Compose 文件中声明 <Mono>dns</Mono> 后重建服务：
              </AlertDescription>
            </Alert>
            {!composeService && (
              <Alert>
                <AlertTitle>请把服务键替换为 compose 文件里的服务名</AlertTitle>
                <AlertDescription>
                  未能读取 <Mono>com.docker.compose.service</Mono> 标签，下方示例的服务键是容器名 {container.name}（不是 compose 文件里的服务名），请替换为 <Mono>docker compose config --services</Mono> 列出的对应服务键。
                </AlertDescription>
              </Alert>
            )}
            <div className="relative rounded-lg border bg-muted/40 p-3">
              <pre className="select-all overflow-x-auto font-mono text-xs text-foreground">{composeSnippet}</pre>
              <Button
                size="xs"
                variant="outline"
                className="absolute top-2 right-2"
                onClick={() => void copy(composeSnippet, "yaml")}
              >
                {copied === "yaml" ? <Check className="size-3" /> : <Copy className="size-3" />}
                {copied === "yaml" ? "已复制" : "复制"}
              </Button>
            </div>
            <div className="space-y-1.5">
              <p>重建前也可先在宿主机跑对照命令，确认容器当前解析是否绕过了网关：</p>
              <div className="relative rounded-lg border bg-muted/40 p-3">
                <pre className="select-all overflow-x-auto font-mono text-xs text-foreground">{testSnippet}</pre>
                <Button
                  size="xs"
                  variant="outline"
                  className="absolute top-2 right-2"
                  onClick={() => void copy(testSnippet, "cmd")}
                >
                  {copied === "cmd" ? <Check className="size-3" /> : <Copy className="size-3" />}
                  {copied === "cmd" ? "已复制" : "复制"}
                </Button>
              </div>
            </div>
          </div>
        ) : !container.proxied ? (
          <Alert>
            <LogIn />
            <AlertTitle>需要先加入代理网络</AlertTitle>
            <AlertDescription>
              容器当前未连入 <Mono>{networkName}</Mono>，直接将 DNS 改为 <Mono>{gateway}</Mono> 会导致 DNS 不可达。请先将容器接入代理网络（拖线连到交换机或点下方按钮）。
            </AlertDescription>
          </Alert>
        ) : (
          <div className="space-y-3 text-xs leading-relaxed text-muted-foreground">
            <Alert variant="destructive">
              <ShieldAlert />
              <AlertTitle>此操作会短暂重启并重建容器（高危）</AlertTitle>
              <AlertDescription>
                Docker 不支持热更新容器 DNS。DockFerry 会按当前容器的完整配置重建一个同名新容器并替换旧容器。
              </AlertDescription>
            </Alert>
            <ul className="list-disc space-y-1.5 pl-5">
              <li>
                目标 DNS：<Mono className="text-foreground">{gateway}</Mono>（{networkName} 网关）。
              </li>
              <li>
                重建使用原镜像，启动前核对挂载和卷名。请先备份重要数据，共享卷内的写入无法自动撤销。
              </li>
              <li>
                检测到可写层有变更时会拒绝替换。容器须在运行中，并能执行 <Mono>nslookup</Mono> 验证网关解析。
              </li>
              <li>
                服务会暂时中断，容器 ID 将更新。失败时会尝试恢复，请按返回状态核实新旧容器，勿直接删除备份。
              </li>
              <li>
                开启了 <Mono>--rm</Mono>（AutoRemove）的临时容器会被拒绝，避免停止即丢失。
              </li>
            </ul>
          </div>
        )}

        <DialogFooter>
          <Button variant="outline" disabled={inject.isPending} onClick={() => onOpenChange(false)}>
            {isCompose || isHost ? "知道了" : "取消"}
          </Button>
          {!isHost && !isCompose && !container.proxied && onJoinProxy && (
            <Button
              disabled={container.state !== "running"}
              onClick={() => {
                onJoinProxy(container);
                onOpenChange(false);
              }}
            >
              <LogIn /> 先加入代理网络
            </Button>
          )}
          {!isHost && !isCompose && container.proxied && (
            <Button
              variant="destructive"
              disabled={inject.isPending}
              onClick={() => inject.mutate(container.id)}
            >
              {inject.isPending ? <Loader2 className="animate-spin" /> : <Globe />}
              {inject.isPending ? "重建并注入中…" : "确认重建并注入 DNS"}
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
