"use client";

import { useEffect, useState } from "react";
import { Controller, useForm } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { CheckCircle2, Loader2, RefreshCw, Save, Wrench, XCircle } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { PageHeader, Section } from "@/components/common/page-header";
import { Field, SwitchRow } from "@/components/common/field";
import { Mono } from "@/components/common/format";
import { StatusBadge } from "@/components/common/status-badge";
import { OutboundSelect } from "@/components/common/outbound-select";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { ErrorState } from "@/components/common/empty-state";
import { useActionMutation } from "@/hooks/use-api";
import { useContainers } from "@/hooks/queries";
import { networkApi } from "@/lib/api/containers";
import { qk } from "@/lib/query-keys";
import { autoJoinSchema, networkInputSchema, type AutoJoin, type Container, type NetworkInput } from "@/schemas/container";
import { formatClock } from "@/lib/utils";
import { ContainerDrawer } from "./container-drawer";
import { useContainerProxy } from "./container-proxy-toggle";
import { DnsInjectDialog } from "./dns-inject-dialog";
import { TopologyCanvas } from "./topology-canvas";

const STATUS = {
  ok: { label: "正常", badge: "running" as const },
  missing: { label: "缺失", badge: "error" as const },
  drift: { label: "配置漂移", badge: "warning" as const },
};

function AutoJoinForm() {
  const { data } = useQuery({ queryKey: qk.network.autoJoin(), queryFn: networkApi.getAutoJoin });
  const { data: containers } = useContainers(false);
  const form = useForm<AutoJoin>({ resolver: zodResolver(autoJoinSchema) });
  useEffect(() => {
    if (data) form.reset(data);
  }, [data, form]);
  const save = useActionMutation((v: AutoJoin) => networkApi.setAutoJoin(v), { invalidate: [qk.network.autoJoin()], success: "自动加入规则已保存" });
  const v = form.watch();
  const matches = (containers ?? []).filter((c) => {
    if (!v.enabled) return false;
    const [lk, lv] = (v.labelSelector ?? "").split("=");
    const byLabel = lk && c.labels[lk.trim()] === (lv ?? "").trim();
    let byName = false;
    try {
      byName = !!v.nameRegex && new RegExp(v.nameRegex).test(c.name);
    } catch {
      /* ignore */
    }
    return byLabel || byName;
  });
  if (!data) return <Skeleton className="h-64" />;
  return (
    <Section title="自动加入规则" description="新容器启动时，满足任一条件即自动加入 dockferry-net">
      <form className="space-y-3" onSubmit={form.handleSubmit((x) => save.mutate(x))}>
        <Controller control={form.control} name="enabled" render={({ field }) => <SwitchRow title="启用自动加入" description="由 dockferry-core 监听 Docker 事件"><Switch checked={field.value} onCheckedChange={field.onChange} /></SwitchRow>} />
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label="按 label 匹配" hint="格式 key=value">
            <Input className="font-mono" {...form.register("labelSelector")} placeholder="dockferry.proxy=true" />
          </Field>
          <Field label="按名称正则匹配">
            <Input className="font-mono" {...form.register("nameRegex")} placeholder="^(sonarr|radarr)$" />
          </Field>
          <Field label="默认出站">
            <Controller control={form.control} name="defaultOutbound" render={({ field }) => <OutboundSelect allowRule allowBlock={false} value={field.value} onChange={field.onChange} className="w-full" />} />
          </Field>
          <Controller control={form.control} name="restartOnJoin" render={({ field }) => <SwitchRow title="加入后重启容器" description="确保长连接走代理"><Switch checked={field.value} onCheckedChange={field.onChange} /></SwitchRow>} />
        </div>
        <div className="rounded-lg border bg-muted/30 p-3 text-xs">
          <div className="mb-1.5 text-muted-foreground">当前会匹配 {matches.length} 个容器：</div>
          <div className="flex flex-wrap gap-1">
            {matches.map((c) => <Badge key={c.id} variant={c.proxied ? "default" : "outline"}>{c.name}</Badge>)}
            {matches.length === 0 && <span className="text-muted-foreground">无</span>}
          </div>
        </div>
        <div className="flex justify-end">
          <Button type="submit" size="sm" disabled={save.isPending}>{save.isPending ? <Loader2 className="animate-spin" /> : <Save />} 保存</Button>
        </div>
      </form>
    </Section>
  );
}

export function NetworkPage({ embedded }: { embedded?: boolean } = {}) {
  const net = useQuery({ queryKey: qk.network.get(), queryFn: networkApi.get });
  const containers = useContainers();
  const { mutation, restart } = useContainerProxy();
  const [openId, setOpenId] = useState<string | null>(null);
  const [dnsTarget, setDnsTarget] = useState<Container | null>(null);
  const form = useForm<NetworkInput>({ resolver: zodResolver(networkInputSchema) });
  useEffect(() => {
    if (net.data) {
      const { driver, subnet, gateway, gwPriority, ipv6 } = net.data;
      form.reset({ driver, subnet, gateway, gwPriority, ipv6 });
    }
  }, [net.data, form]);
  const update = useActionMutation((v: NetworkInput) => networkApi.update(v), { invalidate: [qk.network.get()], success: "网络参数已保存，需要修复以生效" });
  const repair = useActionMutation(() => networkApi.repair(), { invalidate: [qk.network.get(), qk.containers.all], success: "dockferry-net 与 nftables 规则已修复" });
  const e = form.formState.errors;

  if (net.error) return <ErrorState error={net.error} onRetry={() => void net.refetch()} />;
  const n = net.data;
  const actions = (
    <>
      <Button variant="outline" size="sm" onClick={() => void net.refetch()} disabled={net.isFetching}>
        <RefreshCw className={net.isFetching ? "animate-spin" : undefined} /> 重新检查
      </Button>
      <ConfirmDialog
        trigger={<Button size="sm" disabled={repair.isPending}>{repair.isPending ? <Loader2 className="animate-spin" /> : <Wrench />} {n?.status === "missing" ? "一键创建" : "一键修复"}</Button>}
        title="重建 dockferry-net 与 nftables 规则？"
        description="会短暂断开 dockferry-net 中的容器（约 1–2 秒），完成后自动重新连接。"
        confirmLabel="执行"
        destructive={false}
        onConfirm={() => repair.mutateAsync(undefined)}
      />
    </>
  );

  return (
    <>
      {!embedded ? (
        <PageHeader
          title="代理网络"
          description="加入此网络的容器，流量经 TPROXY 进入 sing-box"
          actions={actions}
        />
      ) : (
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <p className="text-sm text-muted-foreground">管理 dockferry-net 子网参数、nftables 透明代理规则与自动加入策略</p>
          <div className="flex items-center gap-2">{actions}</div>
        </div>
      )}
      {!n ? (
        <Skeleton className="h-40" />
      ) : (
        <div className="space-y-5">
          {/* 独立访问时顶部嵌入紧凑画布；嵌入容器拓扑 Tab 时不重复渲染 */}
          {!embedded && containers.data && (
            <div className="hidden md:block">
              <TopologyCanvas
                compact
                containers={containers.data}
                network={n}
                repairing={repair.isPending}
                onRepairNetwork={() => repair.mutate(undefined)}
                onToggleProxy={(c, enabled) => mutation.mutate({ c, enabled, outbound: c.outbound })}
                onChangeOutbound={(c, outbound) => mutation.mutate({ c, enabled: true, outbound })}
                onInjectDns={(c) => setDnsTarget(c)}
                onRestart={(c) => restart.mutate(c)}
                onOpenDetail={(c) => setOpenId(c.id)}
              />
            </div>
          )}

          <div className="grid gap-5 xl:grid-cols-2">
          <div className="space-y-4">
            {n.status !== "ok" && (
              <Alert variant="destructive">
                <XCircle />
                <AlertTitle>dockferry-net {STATUS[n.status].label}</AlertTitle>
                <AlertDescription>{n.drift.join("；") || "网络不存在，容器无法走代理"}</AlertDescription>
              </Alert>
            )}
            <Section title="网络状态" actions={<StatusBadge status={STATUS[n.status].badge} label={STATUS[n.status].label} />}>
              <dl className="grid grid-cols-2 gap-3 text-sm sm:grid-cols-3">
                {[
                  ["名称", n.name],
                  ["Driver", n.driver],
                  ["子网", n.subnet],
                  ["网关", n.gateway],
                  ["gw-priority", String(n.gwPriority)],
                  ["成员", `${n.members} 个容器`],
                ].map(([k, val]) => (
                  <div key={k}>
                    <dt className="text-xs text-muted-foreground">{k}</dt>
                    <dd className="mt-0.5"><Mono>{val}</Mono></dd>
                  </div>
                ))}
              </dl>
            </Section>
            <Section title="nftables / 策略路由检查" description={`检查于 ${formatClock(n.checkedAt)}`}>
              <ul className="space-y-2">
                {n.nftables.map((r) => (
                  <li key={r.name} className="flex items-start gap-2 text-sm">
                    {r.ok ? <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-success" /> : <XCircle className="mt-0.5 size-4 shrink-0 text-destructive" />}
                    <div className="min-w-0">
                      <Mono className="block">{r.name}</Mono>
                      <span className="text-xs text-muted-foreground">{r.detail}</span>
                    </div>
                  </li>
                ))}
              </ul>
            </Section>
            <Section title="网络参数" description="修改后需要「一键修复」重建网络">
              <form className="grid gap-3 sm:grid-cols-2" onSubmit={form.handleSubmit((v) => update.mutate(v))}>
                <Field label="Driver">
                  <Controller control={form.control} name="driver" render={({ field }) => (
                    <Select value={field.value} onValueChange={field.onChange}>
                      <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
                      <SelectContent><SelectItem value="bridge">bridge</SelectItem><SelectItem value="macvlan">macvlan</SelectItem></SelectContent>
                    </Select>
                  )} />
                </Field>
                <Field label="gw-priority" error={e.gwPriority?.message} hint="需 Docker 28+，NAS 为 29.x">
                  <Input type="number" className="font-mono" {...form.register("gwPriority", { valueAsNumber: true })} />
                </Field>
                <Field label="子网" error={e.subnet?.message}><Input className="font-mono" {...form.register("subnet")} /></Field>
                <Field label="网关 IP" error={e.gateway?.message}><Input className="font-mono" {...form.register("gateway")} /></Field>
                <Controller control={form.control} name="ipv6" render={({ field }) => <SwitchRow className="sm:col-span-2" title="启用 IPv6" description="关闭时网关会丢弃 v6 出站，防止容器绕过代理"><Switch checked={field.value} onCheckedChange={field.onChange} /></SwitchRow>} />
                <div className="flex justify-end sm:col-span-2">
                  <Button type="submit" size="sm" disabled={update.isPending}>{update.isPending ? <Loader2 className="animate-spin" /> : <Save />} 保存参数</Button>
                </div>
              </form>
            </Section>
          </div>
          <div className="space-y-4">
            <AutoJoinForm />
            <Section title="工作原理">
              <ul className="list-disc space-y-1.5 pl-5 text-xs text-muted-foreground">
                <li>“走代理” = <Mono>docker network connect --gw-priority 100 dockferry-net &lt;容器&gt;</Mono>，默认路由切到 dockferry-net，原网络与端口映射保留。</li>
                <li>不需要重建容器，但<b className="text-foreground">已建立的长连接不会自动切换</b>，必要时重启容器。</li>
                <li>策略路由使用优先级 5100、fwmark 0x1d0、表 233（只匹配从受管网桥进来的包），已避开 Tailscale 的 5210–5270 / 表 52；core 停止时代理容器断网而不是改走直连。</li>
              </ul>
            </Section>
          </div>
        </div>
        </div>
      )}
      <ContainerDrawer id={openId} onOpenChange={(v) => !v && setOpenId(null)} onIdChange={(nextId) => setOpenId(nextId)} />
      <DnsInjectDialog
        container={dnsTarget}
        gateway={n?.gateway}
        networkName={n?.name}
        open={!!dnsTarget}
        onOpenChange={(v) => !v && setDnsTarget(null)}
        onJoinProxy={(c) => mutation.mutate({ c, enabled: true, outbound: c.outbound })}
        onSuccess={(newId) => {
          if (openId && dnsTarget && openId === dnsTarget.id) setOpenId(newId);
        }}
      />
    </>
  );
}
