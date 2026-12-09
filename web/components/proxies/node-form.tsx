"use client";

import { useEffect, type FormEvent } from "react";
import { Controller, useForm, type Path } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { Loader2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { Field } from "@/components/common/field";
import { FormSection } from "@/components/common/page-header";
import { CountryFlag } from "@/components/common/country-flag";
import {
  defaultNodeInput,
  nodeInputSchema,
  nodeWriteSchema,
  optionalNodeSecretFor,
  PROTOCOL_FIELDS,
  PROTOCOL_LABEL,
  PROTOCOLS,
  REGIONS,
  type Node,
  type NodeInput,
  type OptionalNodeSecret,
  type Protocol,
} from "@/schemas/node";
import { cn } from "@/lib/utils";

/** 去掉节点上的元数据字段，只保留表单字段 */
export function toNodeInput(n: Node): NodeInput {
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  const { id, enabled, subscriptionId, latency, testedAt, ...rest } = n;
  return rest as NodeInput;
}

/** 按协议切换字段的动态表单（Zod discriminated union） */
export function NodeForm({
  open,
  onOpenChange,
  initial,
  onSubmit,
  pending,
}: {
  open: boolean;
  onOpenChange: (v: boolean) => void;
  initial?: Node | null;
  onSubmit: (input: NodeInput, clearSecret?: OptionalNodeSecret) => void;
  pending?: boolean;
}) {
  const form = useForm<NodeInput>({
    resolver: zodResolver(nodeInputSchema),
    defaultValues: defaultNodeInput("vless"),
  });
  const protocol = form.watch("protocol");
  const sameProtocol = initial?.protocol === protocol;
  const clearable = sameProtocol ? optionalNodeSecretFor(protocol) : undefined;
  const errors = form.formState.errors as Partial<Record<string, { message?: string }>>;

  useEffect(() => {
    if (open) form.reset(initial ? toNodeInput(initial) : defaultNodeInput("vless"));
  }, [open, initial, form]);

  const switchProtocol = (p: Protocol) => {
    if (p === protocol) return;
    const cur = form.getValues();
    const base = initial?.protocol === p ? toNodeInput(initial) : defaultNodeInput(p);
    form.reset({ ...base, name: cur.name, server: cur.server, port: cur.port, region: cur.region });
  };

  const submit = (event: FormEvent<HTMLFormElement>) => {
    const clear = clearable && new FormData(event.currentTarget).has("clearSecret") ? clearable : undefined;
    void form.handleSubmit((input) => {
      if (!sameProtocol) {
        const result = nodeWriteSchema.safeParse(input);
        if (!result.success) {
          for (const issue of result.error.issues) {
            form.setError(issue.path[0] as Path<NodeInput>, { message: issue.message });
          }
          return;
        }
      }
      onSubmit(input, clear);
    })(event);
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[92svh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{initial ? `编辑节点「${initial.name}」` : "添加节点"}</DialogTitle>
          <DialogDescription>保存后进入草稿</DialogDescription>
        </DialogHeader>
        <form id="node-form" onSubmit={submit} className="space-y-8">
          <FormSection title="协议">
            <div className="flex flex-wrap gap-2">
              {PROTOCOLS.map((p) => (
                <button
                  key={p}
                  type="button"
                  onClick={() => switchProtocol(p)}
                  className={cn(
                    "rounded-md border px-3 py-1.5 text-sm transition-colors",
                    protocol === p ? "border-foreground bg-foreground text-background" : "text-muted-foreground hover:bg-accent hover:text-foreground",
                  )}
                >
                  {PROTOCOL_LABEL[p]}
                </button>
              ))}
            </div>
          </FormSection>
          <FormSection title="基本信息">
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="名称" error={errors.name?.message} className="sm:col-span-2">
              <Input {...form.register("name")} placeholder="例如：香港 01 · IEPL" />
            </Field>
            <Field label="服务器地址" error={errors.server?.message}>
              <Input className="font-mono" {...form.register("server")} placeholder="hk1.example.com" />
            </Field>
            <div className="grid grid-cols-2 gap-3">
              <Field label="端口" error={errors.port?.message}>
                <Input className="font-mono" type="number" {...form.register("port", { valueAsNumber: true })} />
              </Field>
              <Field label="地区">
                <Controller
                  control={form.control}
                  name="region"
                  render={({ field }) => (
                    <Select value={field.value || "none"} onValueChange={(v) => field.onChange(v === "none" ? "" : v)}>
                      <SelectTrigger className="w-full">
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="none"><CountryFlag code="" /> 未知</SelectItem>
                        {Object.entries(REGIONS).map(([code, r]) => (
                          <SelectItem key={code} value={code}>
                            <CountryFlag code={code} /> {r.name}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  )}
                />
              </Field>
            </div>
          </div>
          </FormSection>
          <FormSection title={`${PROTOCOL_LABEL[protocol]} 参数`}>
            <div className="grid gap-4 sm:grid-cols-2">
              {PROTOCOL_FIELDS[protocol].map((f) => {
                const name = f.name as Path<NodeInput>;
                const err = errors[f.name]?.message;
                if (f.kind === "switch")
                  return (
                    <Controller
                      key={`${protocol}-${f.name}`}
                      control={form.control}
                      name={name}
                      render={({ field }) => (
                        <label className="flex items-center justify-between gap-3 rounded-md border bg-background px-3 py-2">
                          <span>
                            <span className="text-sm">{f.label}</span>
                            {f.hint && <span className="block text-xs text-muted-foreground">{f.hint}</span>}
                          </span>
                          <Switch checked={Boolean(field.value)} onCheckedChange={field.onChange} />
                        </label>
                      )}
                    />
                  );
                if (f.kind === "select")
                  return (
                    <Field key={`${protocol}-${f.name}`} label={f.label} error={err}>
                      <Controller
                        control={form.control}
                        name={name}
                        render={({ field }) => (
                          <Select value={String(field.value) || "__empty"} onValueChange={(v) => field.onChange(v === "__empty" ? "" : v)}>
                            <SelectTrigger className="w-full font-mono">
                              <SelectValue />
                            </SelectTrigger>
                            <SelectContent>
                              {f.options.map((o) => (
                                <SelectItem key={o || "__empty"} value={o || "__empty"} className="font-mono">
                                  {o || "（无）"}
                                </SelectItem>
                              ))}
                            </SelectContent>
                          </Select>
                        )}
                      />
                    </Field>
                  );
                return (
                  <Field key={`${protocol}-${f.name}`} label={f.label} error={err} hint={"hint" in f && sameProtocol ? f.hint : undefined}>
                    <Input
                      type={f.kind === "password" ? "password" : f.kind === "number" ? "number" : "text"}
                      className={cn((f.kind === "number" || ("mono" in f && f.mono)) && "font-mono")}
                      placeholder={"placeholder" in f ? f.placeholder : undefined}
                      autoComplete="off"
                      {...form.register(name, f.kind === "number" ? { valueAsNumber: true } : undefined)}
                    />
                    {f.name === clearable && (
                      <label className="flex items-center gap-2 text-sm">
                        <input key={initial?.id} type="checkbox" name="clearSecret" />
                        清除已保存的{f.label}
                      </label>
                    )}
                  </Field>
                );
              })}
            </div>
          </FormSection>
        </form>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button type="submit" form="node-form" disabled={pending}>
            {pending && <Loader2 className="animate-spin" />}
            {initial ? "保存为草稿" : "添加到草稿"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
