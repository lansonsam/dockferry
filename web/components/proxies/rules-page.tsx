"use client";

import { useEffect, useState } from "react";
import { usePathname, useRouter, useSearchParams } from "next/navigation";
import { Controller, useFieldArray, useForm } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { toast } from "sonner";
import { ArrowRight, FlaskConical, ListOrdered, Loader2, Pencil, Plus, Signpost, Trash2, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { PageHeader, Section } from "@/components/common/page-header";
import { Field, SwitchRow } from "@/components/common/field";
import { Mono } from "@/components/common/format";
import { OutboundSelect, OutboundTag } from "@/components/common/outbound-select";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { DragHandle, SortableList } from "@/components/common/sortable-list";
import { EmptyState, QueryState } from "@/components/common/empty-state";
import { useContainers, useRules, useRulesets } from "@/hooks/queries";
import { useDraftMutation } from "@/hooks/use-api";
import { rulesApi } from "@/lib/api/proxies";
import { qk } from "@/lib/query-keys";
import { linesToArray } from "@/schemas/common";
import { RULE_TYPE_LABEL, RULE_TYPES, type MatchType, type Rule, type RuleInput, type RuleTestResult } from "@/schemas/rule";
import { cn, formatNumber } from "@/lib/utils";
import { RulesetsPage } from "./rulesets-page";

const MATCH_TYPES = RULE_TYPES.filter((t): t is MatchType => t !== "logical");
const PLACEHOLDER: Record<MatchType, string> = {
  domain: "www.example.com",
  domain_suffix: "openai.com\nchatgpt.com",
  domain_keyword: "github",
  domain_regex: "^.*\\.example\\.com$",
  geosite: "cn\ngoogle",
  geoip: "cn",
  ip_cidr: "1.1.1.0/24",
  source_ip_cidr: "172.30.0.12/32",
  port: "443\n6881-6889",
  rule_set: "geosite-netflix",
};

const formSchema = z
  .object({
    type: z.enum(RULE_TYPES),
    valuesText: z.string(),
    logicalMode: z.enum(["and", "or"]),
    conditions: z.array(z.object({ type: z.enum(MATCH_TYPES as [MatchType, ...MatchType[]]), valuesText: z.string() })),
    invert: z.boolean(),
    outbound: z.string().min(1, "请选择出站"),
    note: z.string().max(80),
    enabled: z.boolean(),
  })
  .superRefine((v, ctx) => {
    if (v.type === "logical") {
      if (v.conditions.length < 2) ctx.addIssue({ code: "custom", path: ["conditions"], message: "逻辑组合至少需要两个条件" });
      v.conditions.forEach((c, i) => {
        if (linesToArray(c.valuesText).length === 0) ctx.addIssue({ code: "custom", path: ["conditions", i, "valuesText"], message: "至少一个值" });
      });
    } else if (linesToArray(v.valuesText).length === 0) ctx.addIssue({ code: "custom", path: ["valuesText"], message: "至少填写一个匹配值" });
  });
type FormValues = z.infer<typeof formSchema>;

const toForm = (r: Rule | null): FormValues =>
  r
    ? { type: r.type, valuesText: r.values.join("\n"), logicalMode: r.logicalMode, conditions: r.conditions.map((c) => ({ type: c.type, valuesText: c.values.join("\n") })), invert: r.invert, outbound: r.outbound, note: r.note, enabled: r.enabled }
    : { type: "domain_suffix", valuesText: "", logicalMode: "and", conditions: [], invert: false, outbound: "节点选择", note: "", enabled: true };

const fromForm = (v: FormValues): RuleInput => ({
  type: v.type,
  values: v.type === "logical" ? [] : linesToArray(v.valuesText),
  logicalMode: v.logicalMode,
  conditions: v.type === "logical" ? v.conditions.map((c) => ({ type: c.type, values: linesToArray(c.valuesText) })) : [],
  invert: v.invert,
  outbound: v.outbound,
  note: v.note,
  enabled: v.enabled,
});

function ValueHelpers({ type, onAdd }: { type: MatchType; onAdd: (v: string) => void }) {
  const { data: rulesets } = useRulesets();
  const { data: containers } = useContainers(false);
  if (type === "rule_set")
    return (
      <div className="flex flex-wrap gap-1">
        {rulesets?.map((rs) => (
          <button key={rs.id} type="button" className="rounded border px-1.5 py-0.5 font-mono text-xs text-muted-foreground hover:bg-accent" onClick={() => onAdd(rs.tag)}>
            + {rs.tag}
          </button>
        ))}
      </div>
    );
  if (type === "source_ip_cidr")
    return (
      <div className="flex flex-wrap gap-1">
        {containers
          ?.filter((c) => c.proxied)
          .map((c) => {
            const ip = c.networks.find((n) => n.proxy)?.ip;
            return ip ? (
              <button key={c.id} type="button" className="rounded border px-1.5 py-0.5 text-xs text-muted-foreground hover:bg-accent" onClick={() => onAdd(`${ip}/32`)}>
                + {c.name} <span className="font-mono">{ip}</span>
              </button>
            ) : null;
          })}
      </div>
    );
  return null;
}

function RuleEditor({ open, onOpenChange, initial }: { open: boolean; onOpenChange: (v: boolean) => void; initial: Rule | null }) {
  const form = useForm<FormValues>({ resolver: zodResolver(formSchema), defaultValues: toForm(null) });
  const conds = useFieldArray({ control: form.control, name: "conditions" });
  useEffect(() => {
    if (open) form.reset(toForm(initial));
  }, [open, initial, form]);
  const type = form.watch("type");
  const e = form.formState.errors;
  const save = useDraftMutation((v: RuleInput) => (initial ? rulesApi.update(initial.id, v) : rulesApi.create(v)), {
    invalidate: [qk.rules.all, qk.rulesets.all],
    success: initial ? "规则已修改" : "规则已添加到末尾",
    onSuccess: () => onOpenChange(false),
  });
  const append = (path: "valuesText" | `conditions.${number}.valuesText`, v: string) => {
    const cur = form.getValues(path);
    if (!linesToArray(cur).includes(v)) form.setValue(path, cur ? `${cur.trimEnd()}\n${v}` : v);
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[92svh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{initial ? "编辑规则" : "添加规则"}</DialogTitle>
          <DialogDescription>规则从上往下匹配，命中第一条即停止</DialogDescription>
        </DialogHeader>
        <form id="rule-form" className="space-y-3" onSubmit={form.handleSubmit((v) => save.mutate(fromForm(v)))}>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="匹配类型">
              <Controller
                control={form.control}
                name="type"
                render={({ field }) => (
                  <Select value={field.value} onValueChange={(v) => {
                    field.onChange(v);
                    if (v === "logical" && form.getValues("conditions").length === 0)
                      form.setValue("conditions", [{ type: "source_ip_cidr", valuesText: "" }, { type: "domain_suffix", valuesText: "" }]);
                  }}>
                    <SelectTrigger className="w-full"><SelectValue /></SelectTrigger>
                    <SelectContent>
                      {RULE_TYPES.map((t) => <SelectItem key={t} value={t}>{RULE_TYPE_LABEL[t]} <span className="font-mono text-xs text-muted-foreground">{t}</span></SelectItem>)}
                    </SelectContent>
                  </Select>
                )}
              />
            </Field>
            <Field label="出站" error={e.outbound?.message}>
              <Controller control={form.control} name="outbound" render={({ field }) => <OutboundSelect value={field.value} onChange={field.onChange} className="w-full" />} />
            </Field>
          </div>
          {type === "logical" ? (
            <div className="space-y-2 rounded-lg border bg-muted/30 p-3">
              <div className="flex items-center gap-2">
                <span className="text-xs text-muted-foreground">组合方式</span>
                <Controller
                  control={form.control}
                  name="logicalMode"
                  render={({ field }) => (
                    <Select value={field.value} onValueChange={field.onChange}>
                      <SelectTrigger size="sm"><SelectValue /></SelectTrigger>
                      <SelectContent>
                        <SelectItem value="and">AND（全部满足）</SelectItem>
                        <SelectItem value="or">OR（任一满足）</SelectItem>
                      </SelectContent>
                    </Select>
                  )}
                />
              </div>
              {conds.fields.map((f, i) => {
                const ctype = form.watch(`conditions.${i}.type`);
                return (
                  <div key={f.id} className="space-y-1.5 rounded-md border bg-background p-2">
                    <div className="flex items-center gap-2">
                      <Controller
                        control={form.control}
                        name={`conditions.${i}.type`}
                        render={({ field }) => (
                          <Select value={field.value} onValueChange={field.onChange}>
                            <SelectTrigger size="sm" className="flex-1"><SelectValue /></SelectTrigger>
                            <SelectContent>{MATCH_TYPES.map((t) => <SelectItem key={t} value={t}>{RULE_TYPE_LABEL[t]}</SelectItem>)}</SelectContent>
                          </Select>
                        )}
                      />
                      <Button type="button" size="icon-xs" variant="ghost" onClick={() => conds.remove(i)}><X /></Button>
                    </div>
                    <Textarea rows={2} className="font-mono text-xs" placeholder={PLACEHOLDER[ctype]} {...form.register(`conditions.${i}.valuesText`)} />
                    <ValueHelpers type={ctype} onAdd={(v) => append(`conditions.${i}.valuesText`, v)} />
                    {e.conditions?.[i]?.valuesText && <p className="text-xs text-destructive">{e.conditions[i]?.valuesText?.message}</p>}
                  </div>
                );
              })}
              {e.conditions?.message && <p className="text-xs text-destructive">{e.conditions.message}</p>}
              <Button type="button" size="xs" variant="outline" onClick={() => conds.append({ type: "domain_suffix", valuesText: "" })}><Plus /> 添加条件</Button>
            </div>
          ) : (
            <Field label="匹配值（每行一个）" error={e.valuesText?.message}>
              <Textarea rows={4} className="font-mono text-xs" placeholder={PLACEHOLDER[type as MatchType]} {...form.register("valuesText")} />
              <ValueHelpers type={type as MatchType} onAdd={(v) => append("valuesText", v)} />
            </Field>
          )}
          <Field label="备注">
            <Input {...form.register("note")} placeholder="可选" />
          </Field>
          <div className="grid grid-cols-2 gap-3">
            <Controller control={form.control} name="invert" render={({ field }) => <SwitchRow title="取反" description="不匹配时命中"><Switch checked={field.value} onCheckedChange={field.onChange} /></SwitchRow>} />
            <Controller control={form.control} name="enabled" render={({ field }) => <SwitchRow title="启用"><Switch checked={field.value} onCheckedChange={field.onChange} /></SwitchRow>} />
          </div>
        </form>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>取消</Button>
          <Button type="submit" form="rule-form" disabled={save.isPending}>{save.isPending && <Loader2 className="animate-spin" />} 保存为草稿</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function RuleTester({ onHighlight }: { onHighlight: (id: string | null) => void }) {
  const [input, setInput] = useState("api.themoviedb.org");
  const [source, setSource] = useState("172.30.0.11");
  const { data: containers } = useContainers(false);
  const [result, setResult] = useState<RuleTestResult | null>(null);
  const test = useMutation({
    mutationFn: () => rulesApi.test(input, source),
    onSuccess: (r) => {
      setResult(r);
      onHighlight(r.matched?.id ?? null);
    },
    onError: (e) => toast.error(e.message),
  });
  const sources = (containers ?? []).flatMap((c) => c.networks.filter((n) => n.proxy).map((n) => ({ name: c.name, ip: n.ip })));
  return (
    <Section title="规则测试器" description="预演草稿规则。GeoSite/GeoIP/规则集按本地缓存展开（在「规则集」页刷新后可用），端口规则需要显式填写端口，自动策略组由内核决定。" className="scroll-mt-16">
      <form
        id="tester"
        className="flex flex-col gap-2 sm:flex-row"
        onSubmit={(e) => {
          e.preventDefault();
          if (input.trim()) test.mutate();
        }}
      >
        <Input value={input} onChange={(e) => setInput(e.target.value)} className="font-mono sm:flex-1" placeholder="www.netflix.com 或 1.1.1.1:443" />
        <Select value={source} onValueChange={setSource}>
          <SelectTrigger className="sm:w-56"><SelectValue placeholder="来源容器" /></SelectTrigger>
          <SelectContent>
            {sources.map((s) => <SelectItem key={s.ip} value={s.ip}>{s.name} <span className="font-mono text-xs text-muted-foreground">{s.ip}</span></SelectItem>)}
            <SelectItem value="192.168.50.31">NAS 宿主机</SelectItem>
          </SelectContent>
        </Select>
        <Button type="submit" disabled={test.isPending}>{test.isPending ? <Loader2 className="animate-spin" /> : <FlaskConical />} 测试</Button>
      </form>
      {result && (
        <div className="mt-3 space-y-2 rounded-lg border bg-muted/30 p-3 text-sm">
          <div className="flex flex-wrap items-center gap-2">
            <Mono>{result.input}</Mono>
            {result.resolvedIp && <span className="text-xs text-muted-foreground">解析为 <Mono>{result.resolvedIp}</Mono></span>}
            <ArrowRight className="size-3.5 text-muted-foreground" />
            {result.matched ? (
              <span>
                命中第 <b className="font-mono">{(result.index ?? 0) + 1}</b> 条 <Badge variant="secondary" className="font-mono">{result.matched.type}</Badge>
              </span>
            ) : result.inconclusive ? (
              <span className="text-muted-foreground">
                无法确定：途中有规则无法完整预演（规则集未缓存或目标 IP 未知），真实内核可能命中它们；若都不命中则走默认出站「{result.outbound}」。在「规则集」页刷新缓存后可精确预演
              </span>
            ) : (
              <span className="text-muted-foreground">未命中规则，走默认出站「{result.outbound}」</span>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-1.5 text-xs">
            <span className="text-muted-foreground">出站链路：</span>
            {result.chain.map((c, i) => (
              <span key={i} className="flex items-center gap-1.5">
                {i > 0 && <ArrowRight className="size-3 text-muted-foreground" />}
                <OutboundTag value={c} />
              </span>
            ))}
          </div>
        </div>
      )}
    </Section>
  );
}

export function RulesPage() {
  const params = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  const tab = params.get("tab") === "rulesets" ? "rulesets" : "rules";
  const setTab = (next: string) => {
    const sp = new URLSearchParams(params.toString());
    if (next === "rulesets") sp.set("tab", "rulesets");
    else sp.delete("tab");
    const qs = sp.toString();
    router.replace(qs ? `${pathname}?${qs}` : pathname, { scroll: false });
  };

  const qc = useQueryClient();
  const rules = useRules();
  const { data: rulesets } = useRulesets();
  const [editing, setEditing] = useState<Rule | null>(null);
  const [formOpen, setFormOpen] = useState(false);
  const [deleting, setDeleting] = useState<Rule | null>(null);
  const [highlight, setHighlight] = useState<string | null>(null);

  const reorder = useDraftMutation((ids: string[]) => rulesApi.reorder(ids), { invalidate: [], success: "规则顺序已调整" });
  const toggle = useDraftMutation((r: Rule) => rulesApi.update(r.id, { enabled: !r.enabled }), { invalidate: [qk.rules.all], silent: true });
  const remove = useDraftMutation((r: Rule) => rulesApi.remove(r.id), { invalidate: [qk.rules.all], success: "规则已删除" });

  return (
    <>
      <PageHeader
        title="路由规则"
        description={tab === "rulesets" ? "sing-box .srs 二进制规则集，被路由规则和 DNS 规则引用" : "从上往下匹配，拖拽调整优先级"}
        actions={
          tab === "rules" ? (
            <Button size="sm" onClick={() => (setEditing(null), setFormOpen(true))}>
              <Plus /> 添加规则
            </Button>
          ) : undefined
        }
      />
      <div className="mb-6">
        <Tabs value={tab} onValueChange={setTab}>
          <TabsList>
            <TabsTrigger value="rules" className="gap-1.5 px-3.5">
              <Signpost className="size-3.5" /> 路由规则
              {rules.data && <span className="font-mono text-xs text-muted-foreground">{rules.data.length}</span>}
            </TabsTrigger>
            <TabsTrigger value="rulesets" className="gap-1.5 px-3.5">
              <ListOrdered className="size-3.5" /> 规则集
              {rulesets && <span className="font-mono text-xs text-muted-foreground">{rulesets.length}</span>}
            </TabsTrigger>
          </TabsList>
        </Tabs>
      </div>
      {tab === "rulesets" ? (
        <RulesetsPage embedded />
      ) : (
        <>
          <div className="mb-8">
            <RuleTester onHighlight={setHighlight} />
          </div>
          <QueryState query={rules} empty={<EmptyState icon={Signpost} title="还没有路由规则" description="所有流量都会走默认出站"><Button onClick={() => setFormOpen(true)}><Plus /> 添加规则</Button></EmptyState>}>
            {(list) => (
              <div className="overflow-hidden rounded-xl border bg-card">
                <SortableList
                  items={list}
                  onReorder={(next) => {
                    qc.setQueryData(qk.rules.list(), next);
                    reorder.mutate(next.map((r) => r.id));
                  }}
                  className="divide-y"
                  renderItem={(r, { handleProps, index }) => (
                    <div className={cn("flex items-center gap-3 bg-card px-4 py-3.5 text-sm transition-colors", !r.enabled && "opacity-50", highlight === r.id && "bg-accent ring-1 ring-foreground/30 ring-inset")}>
                      <DragHandle {...handleProps} />
                      <span className="w-6 text-right font-mono text-xs text-muted-foreground">{index + 1}</span>
                      <span className="hidden w-28 shrink-0 text-xs text-muted-foreground sm:inline">{RULE_TYPE_LABEL[r.type]}</span>
                      <div className="min-w-0 flex-1">
                        <div className="truncate font-mono text-xs" title={`${r.note ? r.note + " · " : ""}命中 ${formatNumber(r.hits)} 次`}>
                          {r.invert && <span className="mr-1 font-semibold">NOT</span>}
                          {r.type === "logical"
                            ? r.conditions.map((c, i) => (
                                <span key={i}>
                                  {i > 0 && <span className="mx-1 font-semibold">{r.logicalMode.toUpperCase()}</span>}
                                  <span className="text-muted-foreground">{c.type}(</span>
                                  {c.values.join(", ")}
                                  <span className="text-muted-foreground">)</span>
                                </span>
                              ))
                            : r.values.join(", ")}
                        </div>
                      </div>
                      <ArrowRight className="size-3.5 shrink-0 text-muted-foreground" />
                      <OutboundTag value={r.outbound} className="max-w-28 truncate" />
                      <Switch size="sm" checked={r.enabled} onCheckedChange={() => toggle.mutate(r)} aria-label="启用" />
                      <Button size="icon-xs" variant="ghost" aria-label="编辑" onClick={() => (setEditing(r), setFormOpen(true))}><Pencil /></Button>
                      <Button size="icon-xs" variant="ghost" aria-label="删除" className="text-muted-foreground hover:text-destructive" onClick={() => setDeleting(r)}><Trash2 /></Button>
                    </div>
                  )}
                />
                <div className="flex items-center gap-3 border-t bg-muted/30 px-4 py-3.5 text-xs text-muted-foreground">
                  <span className="w-[52px] text-right font-mono">final</span>
                  <span className="flex-1">其余所有流量</span>
                  <ArrowRight className="size-3.5" />
                  <OutboundTag value="节点选择" />
                </div>
              </div>
            )}
          </QueryState>
          <RuleEditor open={formOpen} onOpenChange={setFormOpen} initial={editing} />
          <ConfirmDialog open={!!deleting} onOpenChange={(v) => !v && setDeleting(null)} title="删除这条规则？" description="改动进入草稿，应用前可以放弃。" confirmLabel="删除" onConfirm={() => deleting && remove.mutateAsync(deleting)} />
        </>
      )}
    </>
  );
}
