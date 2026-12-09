"use client";

import { useEffect } from "react";
import { Controller, useForm } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { Loader2, Save } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Skeleton } from "@/components/ui/skeleton";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { PageHeader, Section } from "@/components/common/page-header";
import { Field, SwitchRow } from "@/components/common/field";
import { OutboundSelect } from "@/components/common/outbound-select";
import { ErrorState } from "@/components/common/empty-state";
import { useSettings } from "@/hooks/queries";
import { useDraftMutation } from "@/hooks/use-api";
import { settingsApi } from "@/lib/api/system";
import { qk } from "@/lib/query-keys";
import { PROXY_MODE_LABEL } from "@/schemas/common";
import { settingsSchema, type Settings } from "@/schemas/system";

export function GeneralSettingsPage() {
  const settings = useSettings();
  const form = useForm<Settings>({ resolver: zodResolver(settingsSchema) });
  useEffect(() => {
    if (settings.data) form.reset(settings.data);
  }, [settings.data, form]);
  const save = useDraftMutation(
    (v: Settings) => {
      // eslint-disable-next-line @typescript-eslint/no-unused-vars
      const { mode, ...rest } = v;
      return settingsApi.update(rest);
    },
    { invalidate: [qk.settings()], success: "常规设置已保存为草稿" },
  );
  const e = form.formState.errors;

  if (settings.error) return <ErrorState error={settings.error} onRetry={() => void settings.refetch()} />;
  if (!settings.data) return <Skeleton className="h-[600px]" />;

  const sw = (name: keyof Settings, title: string, description?: string) => (
    <Controller control={form.control} name={name} render={({ field }) => <SwitchRow title={title} description={description}><Switch checked={Boolean(field.value)} onCheckedChange={field.onChange} /></SwitchRow>} />
  );

  return (
    <form onSubmit={form.handleSubmit((v) => save.mutate(v))}>
      <PageHeader
        title="常规设置"
        description="保存后进入草稿"
        actions={<Button type="submit" size="sm" disabled={save.isPending || !form.formState.isDirty}>{save.isPending ? <Loader2 className="animate-spin" /> : <Save />} 保存为草稿</Button>}
      />
      <div className="grid gap-5 lg:grid-cols-2">
        <Section title="代理模式">
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="启动时默认模式" hint={`当前运行：${PROXY_MODE_LABEL[settings.data.mode]}模式（在仪表盘切换，立即生效）`}>
              <Controller control={form.control} name="defaultMode" render={({ field }) => (
                <Select value={field.value} onValueChange={field.onChange}>
                  <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
                  <SelectContent>{(["rule", "global", "direct"] as const).map((m) => <SelectItem key={m} value={m}>{PROXY_MODE_LABEL[m]}</SelectItem>)}</SelectContent>
                </Select>
              )} />
            </Field>
            <Field label="日志级别">
              <Controller control={form.control} name="logLevel" render={({ field }) => (
                <Select value={field.value} onValueChange={field.onChange}>
                  <SelectTrigger className="w-full font-mono"><SelectValue /></SelectTrigger>
                  <SelectContent>{["debug", "info", "warn", "error"].map((l) => <SelectItem key={l} value={l} className="font-mono">{l}</SelectItem>)}</SelectContent>
                </Select>
              )} />
            </Field>
          </div>
        </Section>
        <Section title="入站">
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="mixed 端口（HTTP + SOCKS5）" error={e.mixedPort?.message}><Input type="number" className="font-mono" {...form.register("mixedPort", { valueAsNumber: true })} /></Field>
            <Field label="tproxy 端口" error={e.tproxyPort?.message}><Input type="number" className="font-mono" {...form.register("tproxyPort", { valueAsNumber: true })} /></Field>
          </div>
          {sw("allowLan", "允许局域网连接 mixed 端口", "监听 0.0.0.0，否则只监听 127.0.0.1")}
        </Section>
        <Section title="流量处理">
          {sw("sniff", "协议嗅探（sniff）", "从 TLS / HTTP 中识别域名，用于按域名分流")}
          {sw("sniffOverrideDestination", "用嗅探结果覆盖目标地址", "FakeIP 关闭时可能需要")}
          {sw("ipv6", "IPv6", "关闭后丢弃 v6 出站，防止绕过代理")}
        </Section>
        <Section title="延迟测试与订阅">
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="测试地址" error={e.delayTestUrl?.message} className="sm:col-span-2"><Input className="font-mono text-xs" {...form.register("delayTestUrl")} /></Field>
            <Field label="超时（毫秒）" error={e.delayTimeoutMs?.message}><Input type="number" className="font-mono" {...form.register("delayTimeoutMs", { valueAsNumber: true })} /></Field>
            <Field label="订阅更新使用的出站">
              <Controller control={form.control} name="subscriptionDetour" render={({ field }) => <OutboundSelect value={field.value} onChange={field.onChange} allowBlock={false} className="w-full" />} />
            </Field>
          </div>
        </Section>
      </div>
    </form>
  );
}
