"use client";

import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { ListOrdered, Loader2, Pencil, Plus, RefreshCw, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { PageHeader, Section } from "@/components/common/page-header";
import { Mono } from "@/components/common/format";
import { FormDialog, type FormFieldSpec } from "@/components/common/form-dialog";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { EmptyState, QueryState } from "@/components/common/empty-state";
import { useRulesets } from "@/hooks/queries";
import { useDraftMutation } from "@/hooks/use-api";
import { rulesetsApi } from "@/lib/api/proxies";
import { qk } from "@/lib/query-keys";
import { BUILTIN_RULESETS, rulesetInputSchema, type Ruleset, type RulesetInput } from "@/schemas/ruleset";
import { formatNumber, formatRelative } from "@/lib/utils";

const FIELDS: FormFieldSpec<RulesetInput>[] = [
  { name: "tag", label: "标签", kind: "text", mono: true, placeholder: "geosite-netflix", section: "来源" },
  { name: "format", label: "格式", kind: "select", options: [{ value: "binary", label: "binary（.srs）" }, { value: "source", label: "source（.json）" }] },
  { name: "url", label: "地址", kind: "text", mono: true, full: true, placeholder: "https://.../geosite-netflix.srs" },
  { name: "updateIntervalHours", label: "更新间隔（小时）", kind: "number", section: "更新" },
  { name: "detour", label: "下载出站", kind: "outbound", allowBlock: false, hint: "手动刷新目前支持直连，指定代理出站需要 sing-box" },
];
const EMPTY: RulesetInput = { tag: "", url: "", format: "binary", updateIntervalHours: 24, detour: "节点选择" };

export function RulesetsPage({ embedded }: { embedded?: boolean } = {}) {
  const qc = useQueryClient();
  const rulesets = useRulesets();
  const [editing, setEditing] = useState<Ruleset | null>(null);
  const [formOpen, setFormOpen] = useState(false);
  const [deleting, setDeleting] = useState<Ruleset | null>(null);
  const [refreshing, setRefreshing] = useState<string | null>(null);

  const save = useDraftMutation((v: RulesetInput) => (editing ? rulesetsApi.update(editing.id, v) : rulesetsApi.create(v)), {
    invalidate: [qk.rulesets.all],
    success: (r) => `已保存规则集 ${r.tag}`,
    onSuccess: () => setFormOpen(false),
  });
  const addBuiltin = useDraftMutation((b: (typeof BUILTIN_RULESETS)[number]) => rulesetsApi.create({ tag: b.tag, url: b.url, format: "binary", updateIntervalHours: 24, detour: "节点选择" }), {
    invalidate: [qk.rulesets.all],
    success: (r) => `已添加 ${r.tag}`,
  });
  const remove = useDraftMutation((r: Ruleset) => rulesetsApi.remove(r.id), { invalidate: [qk.rulesets.all], success: "规则集已删除" });
  const refresh = async (r: Ruleset) => {
    setRefreshing(r.id);
    try {
      const res = await rulesetsApi.refresh(r.id);
      toast.success(res.validation === "kernel" ? `${res.tag} 已缓存 ${formatNumber(res.entries)} 条（内核校验通过）` : `${res.tag} 已缓存 ${formatNumber(res.entries)} 条`);
      void qc.invalidateQueries({ queryKey: qk.rulesets.all });
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setRefreshing(null);
    }
  };
  const existing = new Set((rulesets.data ?? []).map((r) => r.tag));

  return (
    <>
      {!embedded ? (
        <PageHeader
          title="规则集"
          description="远程规则集，供路由与 DNS 规则引用。手动刷新下载并校验缓存，二进制格式经 sing-box 校验。"
          actions={<Button size="sm" onClick={() => (setEditing(null), setFormOpen(true))}><Plus /> 添加规则集</Button>}
        />
      ) : (
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <p className="text-sm text-muted-foreground">远程规则集，供路由与 DNS 规则引用；二进制格式经 sing-box 校验。</p>
          <Button size="sm" onClick={() => (setEditing(null), setFormOpen(true))}><Plus /> 添加规则集</Button>
        </div>
      )}
      <QueryState query={rulesets} empty={<EmptyState icon={ListOrdered} title="还没有规则集" description="从下方内置规则集一键添加" />}>
        {(list) => (
          <div className="overflow-x-auto rounded-xl border bg-card">
            <Table className="text-sm">
              <TableHeader>
                <TableRow>
                  <TableHead>标签</TableHead>
                  <TableHead className="hidden lg:table-cell">地址</TableHead>
                  <TableHead>条目</TableHead>
                  <TableHead className="hidden sm:table-cell">引用</TableHead>
                  <TableHead className="hidden md:table-cell">更新</TableHead>
                  <TableHead className="w-28" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {list.map((r) => (
                  <TableRow key={r.id}>
                    <TableCell>
                      <Mono className="font-medium">{r.tag}</Mono>
                      <div className="mt-0.5 flex gap-1">
                        <Badge variant="outline" className="text-xs">{r.format}</Badge>
                        {r.builtin && <Badge variant="secondary" className="text-xs">内置</Badge>}
                      </div>
                    </TableCell>
                    <TableCell className="hidden max-w-md lg:table-cell"><Mono className="block truncate text-xs text-muted-foreground" title={r.url}>{r.url}</Mono></TableCell>
                    <TableCell><Mono>{r.entries ? formatNumber(r.entries) : "—"}</Mono></TableCell>
                    <TableCell className="hidden sm:table-cell">{r.usedBy ? <Badge variant="secondary">{r.usedBy} 条规则</Badge> : <span className="text-xs text-muted-foreground">未使用</span>}</TableCell>
                    <TableCell className="hidden text-xs text-muted-foreground md:table-cell">{r.lastUpdated ? `${formatRelative(r.lastUpdated)} · 每 ${r.updateIntervalHours}h` : `未缓存 · 每 ${r.updateIntervalHours}h`}</TableCell>
                    <TableCell className="text-right">
                      <Button size="icon-xs" variant="ghost" aria-label="更新" onClick={() => void refresh(r)} disabled={refreshing === r.id}>
                        {refreshing === r.id ? <Loader2 className="animate-spin" /> : <RefreshCw />}
                      </Button>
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
      <Section title="内置常用规则集" description="来自 SagerNet/sing-geosite 与 sing-geoip，一键添加" className="mt-4">
        <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-3">
          {BUILTIN_RULESETS.map((b) => (
            <div key={b.tag} className="flex items-center gap-2 rounded-lg border px-3 py-2">
              <div className="min-w-0 flex-1">
                <Mono className="block truncate text-xs">{b.tag}</Mono>
                <span className="text-xs text-muted-foreground">{b.desc}</span>
              </div>
              <Button size="xs" variant={existing.has(b.tag) ? "ghost" : "outline"} disabled={existing.has(b.tag) || addBuiltin.isPending} onClick={() => addBuiltin.mutate(b)}>
                {existing.has(b.tag) ? "已添加" : <><Plus /> 添加</>}
              </Button>
            </div>
          ))}
        </div>
      </Section>
      <FormDialog
        open={formOpen}
        onOpenChange={setFormOpen}
        title={editing ? `编辑规则集 ${editing.tag}` : "添加规则集"}
        schema={rulesetInputSchema}
        defaults={editing ? { tag: editing.tag, url: editing.url, format: editing.format, updateIntervalHours: editing.updateIntervalHours, detour: editing.detour } : EMPTY}
        fields={FIELDS}
        onSubmit={(v) => save.mutate(v)}
        pending={save.isPending}
      />
      <ConfirmDialog
        open={!!deleting}
        onOpenChange={(v) => !v && setDeleting(null)}
        title={`删除规则集 ${deleting?.tag}？`}
        description={deleting?.usedBy ? `还有 ${deleting.usedBy} 条规则引用它，删除后这些规则将无法匹配。` : "改动进入草稿。"}
        confirmLabel="删除"
        onConfirm={() => deleting && remove.mutateAsync(deleting)}
      />
    </>
  );
}
