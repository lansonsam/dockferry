"use client";

import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Loader2, Pencil, Plus, RefreshCw, Save, ShieldBan, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { Label } from "@/components/ui/label";
import { PageHeader, Section, StatCard } from "@/components/common/page-header";
import { Mono } from "@/components/common/format";
import { FormDialog, type FormFieldSpec } from "@/components/common/form-dialog";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { EmptyState, QueryState } from "@/components/common/empty-state";
import { useDnsConfig } from "@/hooks/queries";
import { useActionMutation } from "@/hooks/use-api";
import { dnsApi, dnsFiltersApi } from "@/lib/api/dns";
import { qk } from "@/lib/query-keys";
import { linesToArray } from "@/schemas/common";
import { dnsFilterInputSchema, type DnsConfig, type DnsFilter, type DnsFilterInput } from "@/schemas/dns";
import { cn, formatNumber, formatPercent, formatRelative } from "@/lib/utils";
import { useDnsConfigMutation } from "./dns-config-form";

const FIELDS: FormFieldSpec<DnsFilterInput>[] = [
  { name: "name", label: "名称", kind: "text" },
  { name: "format", label: "格式", kind: "select", options: [{ value: "adguard", label: "AdGuard 规则" }, { value: "hosts", label: "hosts 文件" }] },
  { name: "url", label: "地址", kind: "text", mono: true, full: true },
  { name: "enabled", label: "启用", kind: "switch" },
];
const EMPTY: DnsFilterInput = { name: "", url: "", format: "adguard", enabled: true };

function CustomLists() {
  const { data, dataUpdatedAt } = useDnsConfig();
  return <CustomListsInner key={dataUpdatedAt} data={data} />;
}

function CustomListsInner({ data }: { data: DnsConfig | undefined }) {
  const [block, setBlock] = useState(data?.customBlock.join("\n") ?? "");
  const [allow, setAllow] = useState(data?.customAllow.join("\n") ?? "");
  const [mode, setMode] = useState<DnsConfig["blockMode"]>(data?.blockMode ?? "nxdomain");
  const save = useDnsConfigMutation("过滤设置已保存为草稿");
  return (
    <Section
      title="自定义规则"
      actions={<Button size="sm" onClick={() => save.mutate({ customBlock: linesToArray(block), customAllow: linesToArray(allow), blockMode: mode })} disabled={save.isPending || !data}>{save.isPending ? <Loader2 className="animate-spin" /> : <Save />} 保存为草稿</Button>}
    >
      <div className="space-y-4">
        <div>
          <div className="mb-2 text-xs font-medium text-muted-foreground">拦截方式</div>
          <RadioGroup value={mode} onValueChange={(v) => setMode(v as DnsConfig["blockMode"])} className="flex gap-6">
            <div className="flex items-center gap-2"><RadioGroupItem value="nxdomain" id="m-nx" /><Label htmlFor="m-nx">返回 NXDOMAIN</Label></div>
            <div className="flex items-center gap-2"><RadioGroupItem value="zero_ip" id="m-zero" /><Label htmlFor="m-zero">返回 0.0.0.0</Label></div>
          </RadioGroup>
        </div>
        <div className="grid gap-3 sm:grid-cols-2">
          <div className="space-y-1.5">
            <div className="text-xs font-medium text-muted-foreground">黑名单（每行一个，支持 *.）</div>
            <Textarea rows={8} className="font-mono text-xs" value={block} onChange={(e) => setBlock(e.target.value)} />
          </div>
          <div className="space-y-1.5">
            <div className="text-xs font-medium text-muted-foreground">白名单（优先于所有过滤列表）</div>
            <Textarea rows={8} className="font-mono text-xs" value={allow} onChange={(e) => setAllow(e.target.value)} />
          </div>
        </div>
      </div>
    </Section>
  );
}

export function DnsFiltersPage({ embedded }: { embedded?: boolean } = {}) {
  const qc = useQueryClient();
  const filters = useQuery({ queryKey: qk.dns.filters(), queryFn: dnsFiltersApi.list });
  const stats = useQuery({ queryKey: qk.dns.stats(), queryFn: dnsApi.stats, refetchInterval: 10_000 });
  const [editing, setEditing] = useState<DnsFilter | null>(null);
  const [formOpen, setFormOpen] = useState(false);
  const [deleting, setDeleting] = useState<DnsFilter | null>(null);
  const [refreshing, setRefreshing] = useState<string | null>(null);

  // 过滤列表是运行时数据，不进草稿：保存 / 启停 / 删除后 DNS 前端立即重载
  const save = useActionMutation((v: DnsFilterInput) => (editing ? dnsFiltersApi.update(editing.id, v) : dnsFiltersApi.create(v)), {
    invalidate: [qk.dns.filters()],
    success: (f) => `已保存 ${f.name}，立即生效`,
    onSuccess: () => setFormOpen(false),
  });
  const toggle = useActionMutation((f: DnsFilter) => dnsFiltersApi.update(f.id, { enabled: !f.enabled }), { invalidate: [qk.dns.filters()] });
  const remove = useActionMutation((f: DnsFilter) => dnsFiltersApi.remove(f.id), { invalidate: [qk.dns.filters()], success: "过滤列表已删除，立即生效" });
  const refresh = async (f: DnsFilter) => {
    setRefreshing(f.id);
    try {
      const r = await dnsFiltersApi.refresh(f.id);
      toast.success(`${r.name} 已更新，${formatNumber(r.entries)} 条`);
      void qc.invalidateQueries({ queryKey: qk.dns.filters() });
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setRefreshing(null);
    }
  };
  const total = (filters.data ?? []).filter((f) => f.enabled).reduce((s, f) => s + f.entries, 0);

  return (
    <>
      {!embedded ? (
        <PageHeader title="广告过滤" description="AdGuard / hosts 格式的过滤列表" actions={<Button size="sm" onClick={() => (setEditing(null), setFormOpen(true))}><Plus /> 添加列表</Button>} />
      ) : (
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <p className="text-sm text-muted-foreground">AdGuard / hosts 格式的过滤列表与自定义拦截/白名单</p>
          <Button size="sm" onClick={() => (setEditing(null), setFormOpen(true))}><Plus /> 添加列表</Button>
        </div>
      )}
      <div className="mb-8 grid gap-5 sm:grid-cols-3">
        <StatCard label="生效规则数" value={formatNumber(total)} />
        <StatCard label="今日拦截" value={stats.data ? formatNumber(stats.data.blockedToday) : "—"} />
        <StatCard label="拦截率" value={stats.data ? formatPercent(stats.data.blockRate) : "—"} />
      </div>
      <QueryState query={filters} empty={<EmptyState icon={ShieldBan} title="还没有过滤列表" description="推荐 AdGuard DNS filter 与 anti-AD"><Button onClick={() => setFormOpen(true)}><Plus /> 添加列表</Button></EmptyState>}>
        {(list) => (
          <div className="mb-4 divide-y rounded-xl border bg-card">
            {list.map((f) => (
              <div key={f.id} className={cn("flex flex-wrap items-center gap-3 px-4 py-3", !f.enabled && "opacity-55")}>
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-2">
                    <span className="font-medium">{f.name}</span>
                    <Badge variant="secondary" className="text-xs">{f.format === "adguard" ? "AdGuard" : "hosts"}</Badge>
                  </div>
                  <Mono className="block truncate text-xs text-muted-foreground">{f.url}</Mono>
                </div>
                <div className="text-right text-xs">
                  <Mono className="block">{formatNumber(f.entries)} 条</Mono>
                  <span className="text-muted-foreground">{formatRelative(f.lastUpdated)}</span>
                </div>
                <div className="flex items-center gap-1">
                  <Switch size="sm" checked={f.enabled} onCheckedChange={() => toggle.mutate(f)} />
                  <Button size="icon-xs" variant="ghost" aria-label="更新" onClick={() => void refresh(f)} disabled={refreshing === f.id}>{refreshing === f.id ? <Loader2 className="animate-spin" /> : <RefreshCw />}</Button>
                  <Button size="icon-xs" variant="ghost" aria-label="编辑" onClick={() => (setEditing(f), setFormOpen(true))}><Pencil /></Button>
                  <Button size="icon-xs" variant="ghost" aria-label="删除" className="text-muted-foreground hover:text-destructive" onClick={() => setDeleting(f)}><Trash2 /></Button>
                </div>
              </div>
            ))}
          </div>
        )}
      </QueryState>
      <CustomLists />
      <FormDialog
        open={formOpen}
        onOpenChange={setFormOpen}
        title={editing ? `编辑 ${editing.name}` : "添加过滤列表"}
        schema={dnsFilterInputSchema}
        defaults={editing ? { name: editing.name, url: editing.url, format: editing.format, enabled: editing.enabled } : EMPTY}
        fields={FIELDS}
        onSubmit={(v) => save.mutate(v)}
        pending={save.isPending}
      />
      <ConfirmDialog open={!!deleting} onOpenChange={(v) => !v && setDeleting(null)} title={`删除 ${deleting?.name}？`} confirmLabel="删除" onConfirm={() => deleting && remove.mutateAsync(deleting)} />
    </>
  );
}
