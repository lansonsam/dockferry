"use client";

import { useSpeed } from "@/components/common/speed-progress";

import { useState } from "react";
import { usePathname, useRouter, useSearchParams } from "next/navigation";
import { Database, Filter, Globe, Pencil, Plus, Trash2, Zap } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { PageHeader } from "@/components/common/page-header";
import { Mono } from "@/components/common/format";
import { LatencyPill } from "@/components/common/latency-pill";
import { OutboundTag } from "@/components/common/outbound-select";
import { FormDialog, type FormFieldSpec } from "@/components/common/form-dialog";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { EmptyState, QueryState } from "@/components/common/empty-state";
import { useDnsServers } from "@/hooks/queries";
import { useDraftMutation } from "@/hooks/use-api";
import { dnsServersApi } from "@/lib/api/dns";
import { qk } from "@/lib/query-keys";
import { DNS_GROUP_LABEL, dnsServerGroupSchema, dnsServerInputSchema, type DnsServer, type DnsServerInput } from "@/schemas/dns";
import { cn } from "@/lib/utils";
import { DnsRulesPage } from "./rules-page";
import { DnsCachePage } from "./cache-page";

const FIELDS: FormFieldSpec<DnsServerInput>[] = [
  { name: "tag", label: "名称", kind: "text", placeholder: "Cloudflare DoH", section: "基本" },
  { name: "group", label: "分组", kind: "select", options: dnsServerGroupSchema.options.map((g) => ({ value: g, label: DNS_GROUP_LABEL[g] })) },
  { name: "type", section: "连接", label: "类型", kind: "select", options: ["udp", "tcp", "doh", "dot", "doq", "dhcp"].map((t) => ({ value: t, label: t.toUpperCase() })) },
  { name: "detour", label: "查询出站", kind: "outbound", allowBlock: false },
  { name: "address", label: "地址", kind: "text", mono: true, full: true, placeholder: "https://1.1.1.1/dns-query / tls://8.8.8.8 / 223.5.5.5", hint: "国外上游建议经代理出站" },
  { name: "enabled", label: "启用", kind: "switch" },
];
const EMPTY: DnsServerInput = { tag: "", type: "doh", group: "foreign", address: "", detour: "direct", enabled: true };

export function DnsServersPage() {
  const params = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  const rawTab = params.get("tab");
  const tab = rawTab === "rules" ? "rules" : rawTab === "cache" ? "cache" : "servers";
  const setTab = (next: string) => {
    const sp = new URLSearchParams(params.toString());
    if (next === "rules" || next === "cache") sp.set("tab", next);
    else sp.delete("tab");
    const qs = sp.toString();
    router.replace(qs ? `${pathname}?${qs}` : pathname, { scroll: false });
  };

  const servers = useDnsServers();
  const [editing, setEditing] = useState<DnsServer | null>(null);
  const [formOpen, setFormOpen] = useState(false);
  const [deleting, setDeleting] = useState<DnsServer | null>(null);
  const { progress, test: measure } = useSpeed();
  const testing = progress?.kind === "dns" ? progress.pending : new Set<string>();

  const save = useDraftMutation((v: DnsServerInput) => (editing ? dnsServersApi.update(editing.id, v) : dnsServersApi.create(v)), {
    invalidate: [qk.dns.servers()],
    success: (s) => `已保存上游 ${s.tag}`,
    onSuccess: () => setFormOpen(false),
  });
  const toggle = useDraftMutation((s: DnsServer) => dnsServersApi.update(s.id, { enabled: !s.enabled }), { invalidate: [qk.dns.servers()], silent: true });
  const remove = useDraftMutation((s: DnsServer) => dnsServersApi.remove(s.id), { invalidate: [qk.dns.servers()], success: "上游已删除" });
  const test = (ids: string[]) => measure(ids, "dns");
  return (
    <>
      <PageHeader
        title="DNS 设置"
        description={
          tab === "rules"
            ? "决定不同域名发往哪个上游，以及 FakeIP / IPv6 策略"
            : tab === "cache"
              ? "查看解析缓存命中率并按需清空"
              : "国内直连查询，国外经代理走加密 DNS"
        }
        actions={
          tab === "servers" ? (
            <>
              <Button variant="outline" size="sm" onClick={() => void test((servers.data ?? []).filter((s) => s.enabled).map((s) => s.id))} disabled={testing.size > 0}>
                <Zap /> 全部测速
              </Button>
              <Button size="sm" onClick={() => (setEditing(null), setFormOpen(true))}><Plus /> 添加上游</Button>
            </>
          ) : undefined
        }
      />
      <div className="mb-6">
        <Tabs value={tab} onValueChange={setTab}>
          <TabsList>
            <TabsTrigger value="servers" className="gap-1.5 px-3.5">
              <Globe className="size-3.5" /> 上游服务器
              {servers.data && <span className="font-mono text-xs text-muted-foreground">{servers.data.length}</span>}
            </TabsTrigger>
            <TabsTrigger value="rules" className="gap-1.5 px-3.5">
              <Filter className="size-3.5" /> 分流规则
            </TabsTrigger>
            <TabsTrigger value="cache" className="gap-1.5 px-3.5">
              <Database className="size-3.5" /> 缓存管理
            </TabsTrigger>
          </TabsList>
        </Tabs>
      </div>
      {tab === "rules" ? (
        <DnsRulesPage embedded />
      ) : tab === "cache" ? (
        <DnsCachePage embedded />
      ) : (
        <>
          <QueryState query={servers} empty={<EmptyState icon={Globe} title="还没有 DNS 上游" description="至少需要一个国内与一个国外上游"><Button onClick={() => setFormOpen(true)}><Plus /> 添加上游</Button></EmptyState>}>
            {(list) => (
              <div className="grid gap-5 lg:grid-cols-3">
                {dnsServerGroupSchema.options.map((g) => (
                  <div key={g} className="rounded-xl border bg-card">
                    <div className="flex items-center justify-between border-b px-4 py-2.5">
                      <span className="text-sm font-semibold">{DNS_GROUP_LABEL[g]}</span>
                      <span className="text-xs text-muted-foreground">{list.filter((s) => s.group === g && s.enabled).length} / {list.filter((s) => s.group === g).length} 启用</span>
                    </div>
                    <div className="divide-y">
                      {list.filter((s) => s.group === g).map((s) => (
                        <div key={s.id} className={cn("space-y-1.5 px-4 py-3", !s.enabled && "opacity-55")}>
                          <div className="flex items-center gap-2">
                            <span className="font-medium">{s.tag}</span>
                            <Badge variant="secondary" className="font-mono text-xs uppercase">{s.type}</Badge>
                            <div className="ml-auto flex items-center gap-1">
                              <LatencyPill ms={s.latency} loading={testing.has(s.id)} onTest={() => void test([s.id])} />
                              <Switch size="sm" checked={s.enabled} onCheckedChange={() => toggle.mutate(s)} aria-label="启用" />
                            </div>
                          </div>
                          <Mono className="block truncate text-xs text-muted-foreground">{s.address}</Mono>
                          <div className="flex items-center gap-1 text-xs text-muted-foreground">
                            经 <OutboundTag value={s.detour} />
                            <div className="ml-auto">
                              <Button size="icon-xs" variant="ghost" aria-label="编辑" onClick={() => (setEditing(s), setFormOpen(true))}><Pencil /></Button>
                              <Button size="icon-xs" variant="ghost" aria-label="删除" className="text-muted-foreground hover:text-destructive" onClick={() => setDeleting(s)}><Trash2 /></Button>
                            </div>
                          </div>
                        </div>
                      ))}
                      {list.filter((s) => s.group === g).length === 0 && <p className="px-4 py-6 text-center text-xs text-muted-foreground">暂无</p>}
                    </div>
                  </div>
                ))}
              </div>
            )}
          </QueryState>
          <FormDialog
            open={formOpen}
            onOpenChange={setFormOpen}
            title={editing ? `编辑上游 ${editing.tag}` : "添加上游"}
            schema={dnsServerInputSchema}
            // eslint-disable-next-line @typescript-eslint/no-unused-vars
            defaults={editing ? (({ id, latency, ...rest }) => rest)(editing) : EMPTY}
            fields={FIELDS}
            onSubmit={(v) => save.mutate(v)}
            pending={save.isPending}
          />
          <ConfirmDialog open={!!deleting} onOpenChange={(v) => !v && setDeleting(null)} title={`删除上游 ${deleting?.tag}？`} description="引用它的 DNS 规则需要改用其它上游。" confirmLabel="删除" onConfirm={() => deleting && remove.mutateAsync(deleting)} />
        </>
      )}
    </>
  );
}
