"use client";
import { AUTO_EXCLUDE, matchedNodes } from "@/schemas/group";

import { useSpeed } from "@/components/common/speed-progress";

import { useEffect, useMemo, useState } from "react";
import { Controller, useForm } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Check, Layers, Loader2, Pencil, Plus, Trash2, X, Zap } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { PageHeader } from "@/components/common/page-header";
import { Field } from "@/components/common/field";
import { LatencyPill } from "@/components/common/latency-pill";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { DragHandle, SortableList } from "@/components/common/sortable-list";
import { CardsSkeleton, EmptyState, QueryState } from "@/components/common/empty-state";
import { useGroups, useNodes } from "@/hooks/queries";
import { useDraftMutation } from "@/hooks/use-api";
import { groupsApi } from "@/lib/api/proxies";
import { qk } from "@/lib/query-keys";
import { GROUP_TYPE_LABEL, groupInputSchema, groupTypeSchema, type Group, type GroupInput } from "@/schemas/group";
import { type Node } from "@/schemas/node";
import { CountryFlag } from "@/components/common/country-flag";
import { cn } from "@/lib/utils";

/** 计算策略组实际成员：手动成员 + 正则匹配的启用节点 */
export function effectiveMembers(g: Group, nodes: Node[], groups: Group[]) {
  const enabled = nodes.filter((n) => n.enabled);
  const list = [...g.members];
  if (g.filter) {
    try {
      list.push(...matchedNodes(g, nodes));
    } catch {
      /* ignore */
    }
  }
  const valid = new Set([...enabled.map((n) => n.name), ...groups.map((x) => x.tag), "direct"]);
  return [...new Set(list)].filter((m) => valid.has(m));
}

const EMPTY: GroupInput = { tag: "", type: "selector", members: [], filter: "", testUrl: "https://www.gstatic.com/generate_204", intervalSec: 600, toleranceMs: 120 };

function GroupEditor({ open, onOpenChange, initial, nodes, groups }: { open: boolean; onOpenChange: (v: boolean) => void; initial: Group | null; nodes: Node[]; groups: Group[] }) {
  const form = useForm<GroupInput>({ resolver: zodResolver(groupInputSchema), defaultValues: EMPTY });
  const [pick, setPick] = useState("");
  const e = form.formState.errors;
  useEffect(() => {
    if (open) {
      // eslint-disable-next-line @typescript-eslint/no-unused-vars
      const { id, selected, ...rest } = initial ?? { ...EMPTY, id: "", selected: null };
      form.reset(rest);
    }
  }, [open, initial, form]);
  const members = form.watch("members");
  const excludeFilter = form.watch("excludeFilter");
  const filter = form.watch("filter");
  const type = form.watch("type");
  const save = useDraftMutation((v: GroupInput) => (initial ? groupsApi.update(initial.id, v) : groupsApi.create(v)), {
    invalidate: [qk.groups.all, qk.rules.all],
    success: (g) => `已保存策略组「${g.tag}」`,
    onSuccess: () => onOpenChange(false),
  });
  const candidates = [...groups.filter((g) => g.tag !== initial?.tag).map((g) => ({ v: g.tag, label: `组 · ${g.tag}` })), { v: "direct", label: "直连 direct" }, ...nodes.filter((n) => n.enabled).map((n) => ({ v: n.name, label: n.name }))].filter((c) => !members.includes(c.v));
  let matched: string[] = [];
  let filterError = "";
  if (filter) {
    try {
      matched = matchedNodes({ type, filter, excludeFilter, members }, nodes);
    } catch {
      filterError = "正则表达式无效";
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[92svh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{initial ? `编辑策略组「${initial.tag}」` : "新建策略组"}</DialogTitle>
          <DialogDescription>成员可以是节点、其它策略组，也可以用正则自动匹配节点名</DialogDescription>
        </DialogHeader>
        <form id="group-form" className="space-y-4" onSubmit={form.handleSubmit((v) => save.mutate(v))}>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="组名" error={e.tag?.message}>
              <Input {...form.register("tag")} placeholder="例如：流媒体" />
            </Field>
            <Field label="类型">
              <Controller
                control={form.control}
                name="type"
                render={({ field }) => (
                  <Select value={field.value} onValueChange={(value) => {
                    field.onChange(value);
                    if (!initial && value === "urltest" && !filter && !members.length) {
                      form.setValue("filter", ".*");
                      form.setValue("excludeFilter", AUTO_EXCLUDE);
                    }
                  }}>
                    <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
                    <SelectContent>
                      {groupTypeSchema.options.map((t) => (
                        <SelectItem key={t} value={t}>{GROUP_TYPE_LABEL[t]}（{t}）</SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                )}
              />
            </Field>
          </div>
          <Field label={`成员（${members.length}，拖拽排序）`} error={e.members?.message}>
            <div className="rounded-lg border">
              {members.length === 0 ? (
                <p className="p-3 text-xs text-muted-foreground">还没有手动成员{filter ? "，将只使用正则匹配的节点" : ""}</p>
              ) : (
                <SortableList
                  items={members.map((m) => ({ id: m }))}
                  onReorder={(next) => form.setValue("members", next.map((x) => x.id), { shouldDirty: true })}
                  className="divide-y"
                  renderItem={(item, { handleProps, index }) => (
                    <div className="flex items-center gap-2 bg-card px-2 py-1.5 text-sm">
                      <DragHandle {...handleProps} />
                      <span className="w-5 font-mono text-xs text-muted-foreground">{index + 1}</span>
                      <span className="flex-1 truncate">{item.id}</span>
                      {groups.some((g) => g.tag === item.id) && <Badge variant="outline">组</Badge>}
                      <Button type="button" size="icon-xs" variant="ghost" onClick={() => form.setValue("members", members.filter((m) => m !== item.id))}>
                        <X />
                      </Button>
                    </div>
                  )}
                />
              )}
              <div className="flex gap-2 border-t p-2">
                <Select value={pick} onValueChange={setPick}>
                  <SelectTrigger size="sm" className="flex-1"><SelectValue placeholder="选择要添加的节点或策略组" /></SelectTrigger>
                  <SelectContent>
                    {candidates.map((c) => <SelectItem key={c.v} value={c.v}>{c.label}</SelectItem>)}
                  </SelectContent>
                </Select>
                <Button type="button" size="sm" variant="outline" disabled={!pick} onClick={() => (form.setValue("members", [...members, pick]), setPick(""))}>
                  <Plus /> 添加
                </Button>
              </div>
            </div>
          </Field>
          <Field label="按正则自动匹配节点" error={filterError} hint={filter ? `当前匹配 ${matched.length} 个节点：${matched.slice(0, 4).join("、")}${matched.length > 4 ? "…" : ""}` : "留空则不启用"}>
            <Input className="font-mono" {...form.register("filter")} placeholder="香港|HK" />
          </Field>
          {type === "urltest" && (
            <Button type="button" variant="outline" size="sm" onClick={() => {
              form.setValue("excludeFilter", AUTO_EXCLUDE);
              form.setValue("intervalSec", 600);
              form.setValue("toleranceMs", 120);
            }}>使用推荐排除规则、600 秒间隔和 120 ms 容差</Button>
          )}
          <Field label="排除正则" hint="只影响自动匹配。自动选择使用 .* 时按节点顺序最多取 24 个，手选成员和精确正则不限。">
            <Input className="font-mono" {...form.register("excludeFilter")} />
          </Field>
          {type !== "selector" && (
            <div className="grid gap-3 sm:grid-cols-3">
              <Field label="测试地址" className="sm:col-span-3">
                <Input className="font-mono text-xs" {...form.register("testUrl")} />
              </Field>
              <Field label="测试间隔（秒）" error={e.intervalSec?.message}>
                <Input type="number" className="font-mono" {...form.register("intervalSec", { valueAsNumber: true })} />
              </Field>
              <Field label="容差（ms）" error={e.toleranceMs?.message}>
                <Input type="number" className="font-mono" {...form.register("toleranceMs", { valueAsNumber: true })} />
              </Field>
            </div>
          )}
        </form>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>取消</Button>
          <Button type="submit" form="group-form" disabled={save.isPending}>
            {save.isPending && <Loader2 className="animate-spin" />} 保存为草稿
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export function GroupsPage() {
  const qc = useQueryClient();
  const groups = useGroups();
  const { data: nodes = [] } = useNodes();
  const [editing, setEditing] = useState<Group | null>(null);
  const [formOpen, setFormOpen] = useState(false);
  const [deleting, setDeleting] = useState<Group | null>(null);
  const { progress, test } = useSpeed();
  const nodeByName = useMemo(() => new Map(nodes.map((n) => [n.name, n])), [nodes]);

  // selector 切换节点：立即生效（不走草稿），乐观更新
  const select = useMutation({
    mutationFn: ({ g, member }: { g: Group; member: string }) => groupsApi.select(g.id, member),
    onMutate: ({ g, member }) => {
      const prev = qc.getQueryData<Group[]>(qk.groups.list());
      qc.setQueryData<Group[]>(qk.groups.list(), (o) => o?.map((x) => (x.id === g.id ? { ...x, selected: member } : x)));
      return { prev };
    },
    onSuccess: (_, { g, member }) => {
      toast.success(`「${g.tag}」已切换到 ${member}`);
      void qc.invalidateQueries({ queryKey: qk.egress() });
    },
    onError: (e, _v, ctx) => {
      qc.setQueryData(qk.groups.list(), ctx?.prev);
      toast.error(e.message);
    },
  });
  const reorder = useDraftMutation((ids: string[]) => groupsApi.reorder(ids), { invalidate: [], success: "策略组顺序已调整" });
  const remove = useDraftMutation((g: Group) => groupsApi.remove(g.id), { invalidate: [qk.groups.all], success: (_, g) => `已删除策略组「${g.tag}」` });

  return (
    <>
      <PageHeader
        title="策略组"
        description="点选节点立即生效，拖拽调整顺序"
        actions={<Button size="sm" onClick={() => (setEditing(null), setFormOpen(true))}><Plus /> 新建策略组</Button>}
      />
      <QueryState query={groups} skeleton={<CardsSkeleton />} empty={<EmptyState icon={Layers} title="还没有策略组" description="先创建一个「节点选择」selector 组，再在路由规则中引用它"><Button onClick={() => setFormOpen(true)}><Plus /> 新建策略组</Button></EmptyState>}>
        {(list) => (
          <SortableList
            items={list}
            onReorder={(next) => {
              qc.setQueryData(qk.groups.list(), next);
              reorder.mutate(next.map((g) => g.id));
            }}
            className="space-y-5"
            renderItem={(g, { handleProps }) => {
              const members = effectiveMembers(g, nodes, list);
              const current = g.selected && members.includes(g.selected) ? g.selected : members[0];
              return (
                <div className="rounded-xl border bg-card">
                  <div className="flex flex-wrap items-center gap-3 border-b px-5 py-4">
                    <DragHandle {...handleProps} />
                    <span className="font-medium">{g.tag}</span>
                    <Badge variant="secondary">{GROUP_TYPE_LABEL[g.type]}</Badge>
                    <span className="text-xs text-muted-foreground" title={g.filter ? `正则：${g.filter}` : undefined}>
                      {members.length} 个成员
                    </span>
                    <div className="ml-auto flex items-center gap-1">
                      <Button size="xs" variant="ghost" onClick={() => void test([g.id], "group")} disabled={progress?.phase === "running"}>
                        {progress?.kind === "group" && progress.pending.has(g.id) ? <Loader2 className="animate-spin" /> : <Zap />} 测速
                      </Button>
                      <Button size="icon-xs" variant="ghost" aria-label="编辑" onClick={() => (setEditing(g), setFormOpen(true))}><Pencil /></Button>
                      <Button size="icon-xs" variant="ghost" aria-label="删除" className="text-muted-foreground hover:text-destructive" onClick={() => setDeleting(g)}><Trash2 /></Button>
                    </div>
                  </div>
                  <div className="grid gap-2 p-5 sm:grid-cols-2 lg:grid-cols-3">
                    {members.length === 0 && <p className="text-xs text-muted-foreground">没有可用成员</p>}
                    {members.map((m) => {
                      const node = nodeByName.get(m);
                      const isGroup = list.some((x) => x.tag === m);
                      const active = m === current;
                      const clickable = g.type === "selector";
                      return (
                        <button
                          key={m}
                          type="button"
                          disabled={!clickable || select.isPending}
                          onClick={() => clickable && !active && select.mutate({ g, member: m })}
                          className={cn(
                            "flex items-center gap-2.5 rounded-lg border px-3.5 py-2.5 text-left text-sm transition-colors",
                            active ? "border-foreground/50 bg-accent" : "border-transparent bg-muted/40",
                            clickable && !active && "hover:border-border hover:bg-accent",
                            !clickable && "cursor-default",
                          )}
                        >
                          {active ? <Check className="size-3.5 shrink-0" /> : <span className="size-3.5 shrink-0" />}
                          <span className="min-w-0 flex-1 truncate">
                            {node ? <CountryFlag code={node.region} className="mr-2 align-[-1px]" /> : isGroup ? <Layers className="mr-2 inline size-3.5 align-[-2px] text-muted-foreground" /> : null}
                            {m}
                          </span>
                          {node && <LatencyPill ms={node.latency} className="min-w-14 px-0" />}
                        </button>
                      );
                    })}
                  </div>
                </div>
              );
            }}
          />
        )}
      </QueryState>
      <GroupEditor open={formOpen} onOpenChange={setFormOpen} initial={editing} nodes={nodes} groups={groups.data ?? []} />
      <ConfirmDialog
        open={!!deleting}
        onOpenChange={(v) => !v && setDeleting(null)}
        title={`删除策略组「${deleting?.tag}」？`}
        description="引用这个组的路由规则需要改用其它出站，否则应用时 sing-box check 会失败。"
        confirmLabel="删除"
        onConfirm={() => deleting && remove.mutateAsync(deleting)}
      />
    </>
  );
}
