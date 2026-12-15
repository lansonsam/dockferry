"use client";

import { useEffect, useState } from "react";
import { Controller, useForm } from "react-hook-form";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowRight, Filter, Loader2, Pencil, Plus, Save, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { Skeleton } from "@/components/ui/skeleton";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { PageHeader, Section } from "@/components/common/page-header";
import { Field, SwitchRow } from "@/components/common/field";
import { Mono } from "@/components/common/format";
import { FormDialog, type FormFieldSpec } from "@/components/common/form-dialog";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { DragHandle, SortableList } from "@/components/common/sortable-list";
import { EmptyState, QueryState } from "@/components/common/empty-state";
import { useDnsConfig, useDnsServers } from "@/hooks/queries";
import { useDraftMutation } from "@/hooks/use-api";
import { dnsRulesApi } from "@/lib/api/dns";
import { qk } from "@/lib/query-keys";
import { linesToArray } from "@/schemas/common";
import { dnsRuleInputSchema, type DnsConfig, type DnsRule, type DnsRuleInput } from "@/schemas/dns";
import { cn } from "@/lib/utils";
import { useDnsConfigMutation } from "./dns-config-form";

const MATCH = [
  { value: "domain", label: "完整域名" },
  { value: "domain_suffix", label: "域名后缀" },
  { value: "domain_keyword", label: "域名关键字" },
  { value: "geosite", label: "GeoSite" },
  { value: "rule_set", label: "规则集" },
  { value: "source_ip_cidr", label: "来源（容器）" },
];

type AdvForm = {
  strategy: DnsConfig["strategy"];
  finalServer: string;
  fakeipEnabled: boolean;
  inet4Range: string;
  inet6Range: string;
  excludeText: string;
  antiPollution: DnsConfig["antiPollution"];
  ecsEnabled: boolean;
  ecsSubnet: string;
};

function DnsAdvanced() {
  const { data } = useDnsConfig();
  const { data: servers } = useDnsServers();
  const form = useForm<AdvForm>();
  useEffect(() => {
    if (data)
      form.reset({
        strategy: data.strategy,
        finalServer: data.finalServer,
        fakeipEnabled: data.fakeip.enabled,
        inet4Range: data.fakeip.inet4Range,
        inet6Range: data.fakeip.inet6Range,
        excludeText: data.fakeip.exclude.join("\n"),
        antiPollution: data.antiPollution,
        ecsEnabled: data.ecs.enabled,
        ecsSubnet: data.ecs.subnet,
      });
  }, [data, form]);
  const save = useDnsConfigMutation();
  if (!data) return <Skeleton className="h-96" />;
  const fakeip = form.watch("fakeipEnabled");
  return (
    <form
      className="space-y-4"
      onSubmit={form.handleSubmit((v) =>
        save.mutate({
          strategy: v.strategy,
          finalServer: v.finalServer,
          fakeip: { enabled: v.fakeipEnabled, inet4Range: v.inet4Range, inet6Range: v.inet6Range, exclude: linesToArray(v.excludeText) },
          antiPollution: v.antiPollution,
          ecs: { enabled: v.ecsEnabled, subnet: v.ecsSubnet },
        }),
      )}
    >
      <Section title="FakeIP" description="为国外域名返回假 IP，由 sing-box 按域名路由，减少一次真实解析">
        <Controller control={form.control} name="fakeipEnabled" render={({ field }) => <SwitchRow title="启用 FakeIP"><Switch checked={field.value} onCheckedChange={field.onChange} /></SwitchRow>} />
        <div className={cn("mt-2 grid gap-3 sm:grid-cols-2", !fakeip && "pointer-events-none opacity-50")}>
          <Field label="IPv4 网段"><Input className="font-mono" {...form.register("inet4Range")} /></Field>
          <Field label="IPv6 网段"><Input className="font-mono" {...form.register("inet6Range")} /></Field>
          <Field label="排除列表（每行一个，支持通配）" className="sm:col-span-2"><Textarea rows={4} className="font-mono text-xs" {...form.register("excludeText")} /></Field>
        </div>
      </Section>
      <Section title="解析策略">
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label="默认上游（未命中规则时）">
            <Controller control={form.control} name="finalServer" render={({ field }) => (
              <Select value={field.value} onValueChange={field.onChange}>
                <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
                <SelectContent>{servers?.map((s) => <SelectItem key={s.id} value={s.tag}>{s.tag}</SelectItem>)}</SelectContent>
              </Select>
            )} />
          </Field>
          <Field label="IP 版本策略">
            <Controller control={form.control} name="strategy" render={({ field }) => (
              <Select value={field.value} onValueChange={field.onChange}>
                <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="prefer_ipv4">优先 IPv4</SelectItem>
                  <SelectItem value="prefer_ipv6">优先 IPv6</SelectItem>
                  <SelectItem value="ipv4_only">仅 IPv4</SelectItem>
                  <SelectItem value="ipv6_only">仅 IPv6</SelectItem>
                </SelectContent>
              </Select>
            )} />
          </Field>
          <Field label="国外域名防污染" className="sm:col-span-2">
            <Controller control={form.control} name="antiPollution" render={({ field }) => (
              <Select value={field.value} onValueChange={field.onChange}>
                <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="off">关闭</SelectItem>
                  <SelectItem value="foreign_first">未知域名优先用国外上游</SelectItem>
                  <SelectItem value="verify_cn_ip">先国内查询，结果非中国 IP 时改用国外上游</SelectItem>
                </SelectContent>
              </Select>
            )} />
          </Field>
          <Controller control={form.control} name="ecsEnabled" render={({ field }) => <SwitchRow title="ECS（EDNS Client Subnet）" description="让 CDN 返回就近节点"><Switch checked={field.value} onCheckedChange={field.onChange} /></SwitchRow>} />
          <Field label="ECS 子网"><Input className="font-mono" {...form.register("ecsSubnet")} /></Field>
        </div>
      </Section>
      <div className="flex justify-end">
        <Button type="submit" size="sm" disabled={save.isPending}>{save.isPending ? <Loader2 className="animate-spin" /> : <Save />} 保存为草稿</Button>
      </div>
    </form>
  );
}

const EMPTY: DnsRuleInput = { matchType: "domain_suffix", values: [], server: "Cloudflare DoH", disableCache: false, enabled: true };

export function DnsRulesPage({ embedded }: { embedded?: boolean } = {}) {
  const qc = useQueryClient();
  const rules = useQuery({ queryKey: qk.dns.rules(), queryFn: dnsRulesApi.list });
  const { data: servers } = useDnsServers();
  const [editing, setEditing] = useState<DnsRule | null>(null);
  const [formOpen, setFormOpen] = useState(false);
  const [deleting, setDeleting] = useState<DnsRule | null>(null);

  const fields: FormFieldSpec<DnsRuleInput>[] = [
    { name: "matchType", label: "匹配类型", kind: "select", options: MATCH },
    { name: "server", label: "使用上游", kind: "select", options: (servers ?? []).map((s) => ({ value: s.tag, label: s.tag })) },
    { name: "values", label: "匹配值（每行一个）", kind: "lines", mono: true, placeholder: "cn\napple-cn" },
    { name: "disableCache", label: "不缓存结果", kind: "switch" },
    { name: "enabled", label: "启用", kind: "switch" },
  ];
  const save = useDraftMutation((v: DnsRuleInput) => (editing ? dnsRulesApi.update(editing.id, v) : dnsRulesApi.create(v)), {
    invalidate: [qk.dns.rules()],
    success: "DNS 规则已保存为草稿",
    onSuccess: () => setFormOpen(false),
  });
  const reorder = useDraftMutation((ids: string[]) => dnsRulesApi.reorder(ids), { invalidate: [], success: "DNS 规则顺序已调整" });
  const toggle = useDraftMutation((r: DnsRule) => dnsRulesApi.update(r.id, { enabled: !r.enabled }), { invalidate: [qk.dns.rules()], silent: true });
  const remove = useDraftMutation((r: DnsRule) => dnsRulesApi.remove(r.id), { invalidate: [qk.dns.rules()], success: "DNS 规则已删除" });

  return (
    <>
      {!embedded ? (
        <PageHeader title="分流规则" description="决定每个域名交给哪个上游解析" actions={<Button size="sm" onClick={() => (setEditing(null), setFormOpen(true))}><Plus /> 添加规则</Button>} />
      ) : (
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <p className="text-sm text-muted-foreground">决定每个域名交给哪个上游解析，含 FakeIP 与防污染设置</p>
          <Button size="sm" onClick={() => (setEditing(null), setFormOpen(true))}><Plus /> 添加规则</Button>
        </div>
      )}
      <div className="grid gap-4 xl:grid-cols-[1fr_440px]">
        <div>
          <QueryState query={rules} empty={<EmptyState icon={Filter} title="还没有 DNS 分流规则" description="所有查询都会发往默认上游" />}>
            {(list) => (
              <div className="overflow-hidden rounded-xl border bg-card">
                <SortableList
                  items={list}
                  onReorder={(next) => {
                    qc.setQueryData(qk.dns.rules(), next);
                    reorder.mutate(next.map((r) => r.id));
                  }}
                  className="divide-y"
                  renderItem={(r, { handleProps, index }) => (
                    <div className={cn("flex items-center gap-2 bg-card px-3 py-2.5 text-sm", !r.enabled && "opacity-50")}>
                      <DragHandle {...handleProps} />
                      <span className="w-5 text-right font-mono text-xs text-muted-foreground">{index + 1}</span>
                      <Badge variant="secondary" className="font-mono text-xs">{r.matchType}</Badge>
                      <Mono className="min-w-0 flex-1 truncate text-xs">{r.values.join(", ")}</Mono>
                      {r.disableCache && <Badge variant="outline" className="text-xs">不缓存</Badge>}
                      <ArrowRight className="size-3.5 text-muted-foreground" />
                      <span className="max-w-32 truncate text-xs font-medium text-primary">{r.server}</span>
                      <Switch size="sm" checked={r.enabled} onCheckedChange={() => toggle.mutate(r)} />
                      <Button size="icon-xs" variant="ghost" aria-label="编辑" onClick={() => (setEditing(r), setFormOpen(true))}><Pencil /></Button>
                      <Button size="icon-xs" variant="ghost" aria-label="删除" className="text-muted-foreground hover:text-destructive" onClick={() => setDeleting(r)}><Trash2 /></Button>
                    </div>
                  )}
                />
              </div>
            )}
          </QueryState>
        </div>
        <DnsAdvanced />
      </div>
      <FormDialog
        open={formOpen}
        onOpenChange={setFormOpen}
        title={editing ? "编辑 DNS 规则" : "添加 DNS 规则"}
        schema={dnsRuleInputSchema}
        // eslint-disable-next-line @typescript-eslint/no-unused-vars
        defaults={editing ? (({ id, ...rest }) => rest)(editing) : EMPTY}
        fields={fields}
        onSubmit={(v) => save.mutate(v)}
        pending={save.isPending}
      />
      <ConfirmDialog open={!!deleting} onOpenChange={(v) => !v && setDeleting(null)} title="删除这条 DNS 规则？" confirmLabel="删除" onConfirm={() => deleting && remove.mutateAsync(deleting)} />
    </>
  );
}
