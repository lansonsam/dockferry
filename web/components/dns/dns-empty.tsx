"use client";

import Link from "next/link";
import { useQuery } from "@tanstack/react-query";
import { Button } from "@/components/ui/button";
import { ApiError } from "@/lib/api/client";
import { networkApi } from "@/lib/api/containers";
import { dnsApi } from "@/lib/api/dns";
import { qk } from "@/lib/query-keys";
import type { ContainerDetail } from "@/schemas/container";

export function DnsEmpty({ container }: { container?: ContainerDetail }) {
  if (container && !container.proxied) {
    return <p className="text-xs text-muted-foreground">暂无该容器的查询记录。它当前未加入代理网络。</p>;
  }
  if (container && container.state !== "running") {
    return <p className="text-xs text-muted-foreground">暂无该容器的查询记录。请在容器运行时检查 DNS。</p>;
  }
  return (
    <div className="mx-auto max-w-lg space-y-2 rounded-lg border bg-muted/20 p-3 text-xs leading-relaxed text-muted-foreground">
      <p className="font-medium text-foreground">{container ? "已加入代理网络，暂未识别到此容器的 DNS 查询" : "等待新的 DNS 查询"}</p>
      <DnsCheck container={container} />
    </div>
  );
}

// 只在空日志时检查，避免每次轮询容器详情都让宿主机运行 nft 和 ip。
function DnsCheck({ container }: { container?: ContainerDetail }) {
  const stats = useQuery({ queryKey: qk.dns.stats(), queryFn: dnsApi.stats, retry: false });
  const network = useQuery({ queryKey: qk.network.get(), queryFn: networkApi.get, enabled: stats.isSuccess, retry: false });
  if (stats.error || network.error) {
    const err = stats.error ?? network.error;
    return (
      <>
        <p>{err instanceof ApiError && err.code === "DNS_FRONT_UNAVAILABLE" ? err.message
          : stats.error ? "无法读取 DNS 监听状态。" : "无法读取代理网络，请检查 Docker 连接和网关状态。"}</p>
        <Button size="sm" variant="outline" onClick={() => void (stats.error ? stats : network).refetch()}>重新检查</Button>
      </>
    );
  }
  if (!network.data || !stats.data) return <p>正在检查 DNS 监听和代理网络…</p>;
  const { gateway, status } = network.data;
  if (status !== "ok") {
    return (
      <p>
        {status === "missing" ? "代理网络不存在。" : "代理网络与预期配置不一致。"}
        <Link className="underline" href="/containers?tab=network">查看网关和端口 53 重定向规则</Link>
      </p>
    );
  }
  const configured = container?.configuredDns?.includes(gateway);
  return (
    <>
      <p>
        {configured ? "Docker DNS 已包含网关。应用缓存或加密 DNS 可能使查询不经过网关。"
          : "加入代理网络不会改写 Docker DNS。内置解析器 127.0.0.11 转发的查询可能绕过网关。"}
      </p>
      <p>在{container ? "此容器" : "已加入代理网络的容器"}内依次执行，观察
        {container ? <Link className="underline" href="/monitor/logs?tab=dns">全局查询日志</Link> : "本页"}是否出现对应域名。</p>
      <pre className="select-all overflow-x-auto rounded-md border bg-background px-2 py-1.5 text-foreground">{`nslookup example.org\nnslookup example.com ${gateway}`}</pre>
      {configured ? (
        <p>若只有第二条有记录，请检查容器内的解析配置。若只显示来源 IP，请核对容器的网络地址。</p>
      ) : (
        <p>若只有第二条有记录且解析成功，可在对应 Compose 服务中设置 <code className="select-all text-foreground">{`dns: ["${gateway}"]`}</code>，重建该服务后确认它仍在代理网络中。</p>
      )}
      <p>若两条都没有记录，请检查<Link className="underline" href="/containers?tab=network">代理网络</Link>中的 DNS 重定向规则。</p>
    </>
  );
}
