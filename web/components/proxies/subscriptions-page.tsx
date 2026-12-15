"use client";

import { useEffect, useState } from "react";
import { useForm, Controller } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { CheckCircle2, ChevronDown, History, Loader2, Pencil, Plus, RefreshCw, Rss, Trash2, XCircle } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { Progress } from "@/components/ui/progress";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { PageHeader } from "@/components/common/page-header";
import { Field, SwitchRow } from "@/components/common/field";
import { Mono } from "@/components/common/format";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { CardsSkeleton, EmptyState, QueryState } from "@/components/common/empty-state";
import { useSubscriptions } from "@/hooks/queries";
import { useDraftMutation } from "@/hooks/use-api";
import { subscriptionsApi } from "@/lib/api/proxies";
import { qk } from "@/lib/query-keys";
import { subscriptionInputSchema, type Subscription, type SubscriptionInput } from "@/schemas/subscription";
import { cn, daysUntil, formatBytes, formatDateTime, formatRelative } from "@/lib/utils";

const EMPTY: SubscriptionInput = { name: "", url: "", enabled: true, autoUpdateHours: 12, include: "", exclude: "", renameRules: "" };

function SubscriptionForm({ open, onOpenChange, initial }: { open: boolean; onOpenChange: (v: boolean) => void; initial: Subscription | null }) {
  const form = useForm<SubscriptionInput>({ resolver: zodResolver(subscriptionInputSchema), defaultValues: EMPTY });
  const e = form.formState.errors;
  useEffect(() => {
    if (open)
      form.reset(
        initial
          ? { name: initial.name, url: initial.url, enabled: initial.enabled, autoUpdateHours: initial.autoUpdateHours, include: initial.include, exclude: initial.exclude, renameRules: initial.renameRules }
          : EMPTY,
      );
  }, [open, initial, form]);
  const save = useDraftMutation((v: SubscriptionInput) => (initial ? subscriptionsApi.update(initial.id, v) : subscriptionsApi.create(v)), {
    invalidate: [qk.subscriptions.all],
    success: (s) => `已保存订阅「${s.name}」`,
    onSuccess: () => onOpenChange(false),
  });
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{initial ? "编辑订阅" : "添加订阅"}</DialogTitle>
          <DialogDescription>订阅拉取通过「常规设置 → 订阅更新出站」进行</DialogDescription>
        </DialogHeader>
        <form id="sub-form" className="space-y-3" onSubmit={form.handleSubmit((v) => save.mutate(v))}>
          <Field label="名称" error={e.name?.message}>
            <Input {...form.register("name")} placeholder="机场 A" />
          </Field>
          <Field label="订阅地址" error={e.url?.message}>
            <Input className="font-mono text-xs" {...form.register("url")} placeholder="https://..." />
          </Field>
          <div className="grid grid-cols-2 gap-3">
            <Field label="自动更新间隔（小时，0 = 不自动）" error={e.autoUpdateHours?.message}>
              <Input type="number" className="font-mono" {...form.register("autoUpdateHours", { valueAsNumber: true })} />
            </Field>
            <Controller
              control={form.control}
              name="enabled"
              render={({ field }) => (
                <SwitchRow title="启用" description="禁用后不更新、节点不参与">
                  <Switch checked={field.value} onCheckedChange={field.onChange} />
                </SwitchRow>
              )}
            />
          </div>
          <div className="grid grid-cols-2 gap-3">
            <Field label="包含（正则）" hint="只保留匹配的节点名">
              <Input className="font-mono text-xs" {...form.register("include")} placeholder="香港|日本" />
            </Field>
            <Field label="排除（正则）" hint="去掉匹配的节点名">
              <Input className="font-mono text-xs" {...form.register("exclude")} placeholder="过期|剩余" />
            </Field>
          </div>
          <Field label="重命名规则" hint="每行一条：正则=>替换文本">
            <Textarea rows={3} className="font-mono text-xs" {...form.register("renameRules")} placeholder={"^\\[A\\]\\s*=>\nIEPL=>专线"} />
          </Field>
        </form>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>取消</Button>
          <Button type="submit" form="sub-form" disabled={save.isPending}>
            {save.isPending && <Loader2 className="animate-spin" />} 保存为草稿
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function UsageBar({ s }: { s: Subscription }) {
  if (!s.usage) return <p className="text-xs text-muted-foreground">无流量信息（未提供 subscription-userinfo）</p>;
  const used = s.usage.upload + s.usage.download;
  const ratio = s.usage.total ? used / s.usage.total : 0;
  const days = s.usage.expire ? daysUntil(s.usage.expire) : null;
  return (
    <div className="space-y-1.5">
      <Progress value={Math.min(100, ratio * 100)} className="h-1.5" />
      <div className="flex flex-wrap justify-between gap-2 text-xs text-muted-foreground">
        <span>
          已用 <Mono className="text-foreground">{formatBytes(used)}</Mono> / <Mono>{formatBytes(s.usage.total)}</Mono>
          （剩余 <Mono>{formatBytes(Math.max(0, s.usage.total - used))}</Mono>）
        </span>
        {days !== null && (
          <span className={cn(days <= 10 && "text-warning")}>
            {formatDateTime(s.usage.expire).slice(0, 10)} 到期（{days} 天）
          </span>
        )}
      </div>
    </div>
  );
}

export function SubscriptionsPage({ embedded }: { embedded?: boolean } = {}) {
  const qc = useQueryClient();
  const subs = useSubscriptions();
  const [formOpen, setFormOpen] = useState(false);
  const [editing, setEditing] = useState<Subscription | null>(null);
  const [deleting, setDeleting] = useState<Subscription | null>(null);
  const [refreshing, setRefreshing] = useState<Set<string>>(new Set());

  const refresh = async (ids: string[]) => {
    setRefreshing(new Set(ids));
    const results = await Promise.allSettled(ids.map((id) => subscriptionsApi.refresh(id)));
    setRefreshing(new Set());
    results.forEach((r) => {
      if (r.status === "fulfilled") {
        const h = r.value.history[0];
        if (h?.ok) toast.success(`「${r.value.name}」${h.message}`);
        else toast.error(`「${r.value.name}」更新失败`, { description: h?.message });
      } else toast.error((r.reason as Error).message);
    });
    void qc.invalidateQueries({ queryKey: qk.subscriptions.all });
    void qc.invalidateQueries({ queryKey: qk.nodes.all });
    void qc.invalidateQueries({ queryKey: qk.config.pending() });
  };

  const toggle = useMutation({
    mutationFn: ({ id, enabled }: { id: string; enabled: boolean }) => subscriptionsApi.update(id, { enabled }),
    onMutate: ({ id, enabled }) => {
      const prev = qc.getQueryData<Subscription[]>(qk.subscriptions.list());
      qc.setQueryData<Subscription[]>(qk.subscriptions.list(), (o) => o?.map((s) => (s.id === id ? { ...s, enabled } : s)));
      return { prev };
    },
    onError: (e, _v, ctx) => {
      qc.setQueryData(qk.subscriptions.list(), ctx?.prev);
      toast.error(e.message);
    },
    onSettled: () => void qc.invalidateQueries({ queryKey: qk.config.pending() }),
  });
  const remove = useDraftMutation((s: Subscription) => subscriptionsApi.remove(s.id), {
    invalidate: [qk.subscriptions.all, qk.nodes.all, qk.groups.all],
    success: (_, s) => `已删除订阅「${s.name}」及其节点`,
  });

  const actions = (
    <>
      <Button variant="outline" size="sm" disabled={refreshing.size > 0 || !subs.data?.length} onClick={() => void refresh((subs.data ?? []).filter((s) => s.enabled).map((s) => s.id))}>
        {refreshing.size > 0 ? <Loader2 className="animate-spin" /> : <RefreshCw />} 全部更新
      </Button>
      <Button size="sm" onClick={() => (setEditing(null), setFormOpen(true))}>
        <Plus /> 添加订阅
      </Button>
    </>
  );

  return (
    <>
      {!embedded ? (
        <PageHeader title="订阅" description="自动拉取并更新节点" actions={actions} />
      ) : (
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <p className="text-sm text-muted-foreground">自动拉取并更新节点</p>
          <div className="flex items-center gap-2">{actions}</div>
        </div>
      )}
      <QueryState
        query={subs}
        skeleton={<CardsSkeleton count={3} />}
        empty={
          <EmptyState icon={Rss} title="还没有订阅" description="添加机场订阅地址，节点会自动导入并定期更新">
            <Button onClick={() => setFormOpen(true)}><Plus /> 添加订阅</Button>
          </EmptyState>
        }
      >
        {(list) => (
          <div className="grid gap-5 lg:grid-cols-2">
            {list.map((s) => (
              <div key={s.id} className={cn("rounded-xl border bg-card p-6", !s.enabled && "opacity-60")}>
                <div className="flex items-start gap-3">
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-2">
                      <span className="font-medium">{s.name}</span>
                      <span className="text-xs text-muted-foreground">{s.nodeCount} 个节点</span>
                      {s.history[0] && !s.history[0].ok && <Badge variant="destructive">上次失败</Badge>}
                    </div>
                    <Mono className="mt-1 block truncate text-xs text-muted-foreground" title={s.url}>{s.url}</Mono>
                  </div>
                  <Switch checked={s.enabled} onCheckedChange={(v) => toggle.mutate({ id: s.id, enabled: v })} aria-label="启用" />
                </div>
                <div className="mt-6">
                  <UsageBar s={s} />
                </div>
                <div className="mt-4 text-xs text-muted-foreground">
                  更新于 {formatRelative(s.lastUpdated)}
                </div>
                <Collapsible className="mt-5">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Button size="xs" variant="outline" onClick={() => void refresh([s.id])} disabled={refreshing.has(s.id)}>
                      {refreshing.has(s.id) ? <Loader2 className="animate-spin" /> : <RefreshCw />} 更新
                    </Button>
                    <Button size="xs" variant="outline" onClick={() => (setEditing(s), setFormOpen(true))}><Pencil /> 编辑</Button>
                    <CollapsibleTrigger asChild>
                      <Button size="xs" variant="ghost" className="group"><History /> 更新历史 <ChevronDown className="transition-transform group-data-[state=open]:rotate-180" /></Button>
                    </CollapsibleTrigger>
                    <Button size="xs" variant="ghost" className="ml-auto text-muted-foreground hover:text-destructive" onClick={() => setDeleting(s)}><Trash2 /> 删除</Button>
                  </div>
                  <CollapsibleContent>
                    <ul className="mt-3 space-y-1.5 border-t pt-3">
                      {s.history.length === 0 && <li className="text-xs text-muted-foreground">暂无记录</li>}
                      {s.history.map((h, i) => (
                        <li key={i} className="flex items-start gap-2 text-xs">
                          {h.ok ? <CheckCircle2 className="mt-px size-3.5 text-success" /> : <XCircle className="mt-px size-3.5 text-destructive" />}
                          <Mono className="text-muted-foreground">{formatDateTime(h.at)}</Mono>
                          <span className={cn(!h.ok && "text-destructive")}>{h.message}</span>
                        </li>
                      ))}
                    </ul>
                  </CollapsibleContent>
                </Collapsible>
              </div>
            ))}
          </div>
        )}
      </QueryState>
      <SubscriptionForm open={formOpen} onOpenChange={setFormOpen} initial={editing} />
      <ConfirmDialog
        open={!!deleting}
        onOpenChange={(v) => !v && setDeleting(null)}
        title="删除订阅？"
        description={`将同时删除该订阅下的 ${deleting?.nodeCount ?? 0} 个节点，并从策略组中移除。`}
        confirmText={deleting?.name}
        confirmLabel="删除订阅"
        onConfirm={() => deleting && remove.mutateAsync(deleting)}
      />
    </>
  );
}
