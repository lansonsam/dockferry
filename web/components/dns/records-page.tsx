"use client";

import { useMemo, useState } from "react";
import { usePathname, useRouter, useSearchParams } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { FileInput, Loader2, NotebookText, Pencil, Plus, Search, ShieldBan, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { PageHeader } from "@/components/common/page-header";
import { Mono } from "@/components/common/format";
import { FormDialog, type FormFieldSpec } from "@/components/common/form-dialog";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { EmptyState, QueryState } from "@/components/common/empty-state";
import { useDraftMutation } from "@/hooks/use-api";
import { dnsRecordsApi } from "@/lib/api/dns";
import { qk } from "@/lib/query-keys";
import { dnsRecordInputSchema, type DnsRecord, type DnsRecordInput } from "@/schemas/dns";
import { cn } from "@/lib/utils";
import { DnsFiltersPage } from "./filters-page";

const FIELDS: FormFieldSpec<DnsRecordInput>[] = [
  { name: "domain", label: "域名", kind: "text", mono: true, placeholder: "nas.lan 或 *.home.lan", full: true, section: "记录" },
  { name: "type", label: "类型", kind: "select", options: ["A", "AAAA", "CNAME", "TXT"].map((t) => ({ value: t, label: t })) },
  { name: "ttl", label: "TTL（秒）", kind: "number" },
  { name: "value", label: "记录值", kind: "text", mono: true, placeholder: "192.168.50.31", full: true },
  { name: "enabled", label: "启用", kind: "switch", section: "状态" },
];
const EMPTY: DnsRecordInput = { domain: "", type: "A", value: "", ttl: 600, enabled: true };

function HostsImport({ open, onOpenChange }: { open: boolean; onOpenChange: (v: boolean) => void }) {
  const [text, setText] = useState("");
  const mut = useDraftMutation((t: string) => dnsRecordsApi.importHosts(t), {
    invalidate: [qk.dns.records()],
    success: (r) => `已导入 ${r.added} 条，跳过 ${r.skipped} 条重复`,
    onSuccess: () => (setText(""), onOpenChange(false)),
  });
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>从 hosts 批量导入</DialogTitle>
          <DialogDescription>每行 “IP 域名 [域名…]”，# 开头为注释</DialogDescription>
        </DialogHeader>
        <Textarea rows={10} value={text} onChange={(e) => setText(e.target.value)} className="font-mono text-xs" placeholder={"192.168.50.31  nas.lan  files.home.lan\n192.168.50.20  printer.lan\n# 192.168.50.99 old.lan"} />
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>取消</Button>
          <Button onClick={() => mut.mutate(text)} disabled={!text.trim() || mut.isPending}>{mut.isPending && <Loader2 className="animate-spin" />} 导入</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export function DnsRecordsPage() {
  const params = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  const tab = params.get("tab") === "filters" ? "filters" : "records";
  const setTab = (next: string) => {
    const sp = new URLSearchParams(params.toString());
    if (next === "filters") sp.set("tab", "filters");
    else sp.delete("tab");
    const qs = sp.toString();
    router.replace(qs ? `${pathname}?${qs}` : pathname, { scroll: false });
  };

  const records = useQuery({ queryKey: qk.dns.records(), queryFn: dnsRecordsApi.list });
  const [q, setQ] = useState("");
  const [editing, setEditing] = useState<DnsRecord | null>(null);
  const [formOpen, setFormOpen] = useState(false);
  const [importOpen, setImportOpen] = useState(false);
  const [deleting, setDeleting] = useState<DnsRecord | null>(null);
  const filtered = useMemo(() => (records.data ?? []).filter((r) => !q || r.domain.includes(q) || r.value.includes(q)), [records.data, q]);

  const save = useDraftMutation((v: DnsRecordInput) => (editing ? dnsRecordsApi.update(editing.id, v) : dnsRecordsApi.create(v)), {
    invalidate: [qk.dns.records()],
    success: (r) => `已保存 ${r.domain}`,
    onSuccess: () => setFormOpen(false),
  });
  const toggle = useDraftMutation((r: DnsRecord) => dnsRecordsApi.update(r.id, { enabled: !r.enabled }), { invalidate: [qk.dns.records()], silent: true });
  const remove = useDraftMutation((r: DnsRecord) => dnsRecordsApi.remove(r.id), { invalidate: [qk.dns.records()], success: "记录已删除" });

  return (
    <>
      <PageHeader
        title="记录与过滤"
        description={tab === "filters" ? "命中拦截列表的域名返回 0.0.0.0 或 NXDOMAIN" : "局域网域名，支持 *.home.lan 泛域名"}
        actions={
          tab === "records" ? (
            <>
              <Button variant="outline" size="sm" onClick={() => setImportOpen(true)}><FileInput /> 导入 hosts</Button>
              <Button size="sm" onClick={() => (setEditing(null), setFormOpen(true))}><Plus /> 添加记录</Button>
            </>
          ) : undefined
        }
      />
      <div className="mb-6">
        <Tabs value={tab} onValueChange={setTab}>
          <TabsList>
            <TabsTrigger value="records" className="gap-1.5 px-3.5">
              <NotebookText className="size-3.5" /> 本地记录
              {records.data && <span className="font-mono text-xs text-muted-foreground">{records.data.length}</span>}
            </TabsTrigger>
            <TabsTrigger value="filters" className="gap-1.5 px-3.5">
              <ShieldBan className="size-3.5" /> 广告过滤
            </TabsTrigger>
          </TabsList>
        </Tabs>
      </div>
      {tab === "filters" ? (
        <DnsFiltersPage embedded />
      ) : (
        <>
          <div className="relative mb-3 w-full sm:w-64">
            <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
            <Input data-page-search value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索域名或记录值" className="pl-8" />
          </div>
          <QueryState query={{ ...records, data: records.data ? filtered : undefined }} empty={<EmptyState icon={NotebookText} title={q ? "没有匹配的记录" : "还没有本地记录"} description="例如 nas.lan → 192.168.50.31"><Button onClick={() => setFormOpen(true)}><Plus /> 添加记录</Button></EmptyState>}>
            {(list) => (
              <div className="overflow-hidden rounded-xl border bg-card">
                <Table className="text-sm">
                  <TableHeader>
                    <TableRow>
                      <TableHead>域名</TableHead>
                      <TableHead>类型</TableHead>
                      <TableHead>记录值</TableHead>
                      <TableHead className="hidden sm:table-cell">TTL</TableHead>
                      <TableHead>启用</TableHead>
                      <TableHead className="w-20" />
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {list.map((r) => (
                      <TableRow key={r.id} className={cn(!r.enabled && "opacity-50")}>
                        <TableCell>
                          <Mono>{r.domain}</Mono>
                          {r.domain.startsWith("*.") && <Badge variant="outline" className="ml-2 text-xs">泛域名</Badge>}
                        </TableCell>
                        <TableCell><Badge variant="secondary" className="font-mono text-xs">{r.type}</Badge></TableCell>
                        <TableCell><Mono className="block max-w-64 truncate">{r.value}</Mono></TableCell>
                        <TableCell className="hidden sm:table-cell"><Mono className="text-muted-foreground">{r.ttl}s</Mono></TableCell>
                        <TableCell><Switch size="sm" checked={r.enabled} onCheckedChange={() => toggle.mutate(r)} /></TableCell>
                        <TableCell className="text-right">
                          <Button size="icon-xs" variant="ghost" aria-label="编辑" onClick={() => (setEditing(r), setFormOpen(true))}><Pencil /></Button>
                          <Button size="icon-xs" variant="ghost" aria-label="删除" className="text-muted-foreground hover:text-destructive" onClick={() => setDeleting(r)}><Trash2 /></Button>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </div>
            )}
          </QueryState>
          <FormDialog
            open={formOpen}
            onOpenChange={setFormOpen}
            title={editing ? `编辑 ${editing.domain}` : "添加本地记录"}
            schema={dnsRecordInputSchema}
            // eslint-disable-next-line @typescript-eslint/no-unused-vars
            defaults={editing ? (({ id, ...rest }) => rest)(editing) : EMPTY}
            fields={FIELDS}
            onSubmit={(v) => save.mutate(v)}
            pending={save.isPending}
          />
          <HostsImport open={importOpen} onOpenChange={setImportOpen} />
          <ConfirmDialog open={!!deleting} onOpenChange={(v) => !v && setDeleting(null)} title={`删除 ${deleting?.domain} ${deleting?.type}？`} confirmLabel="删除" onConfirm={() => deleting && remove.mutateAsync(deleting)} />
        </>
      )}
    </>
  );
}
