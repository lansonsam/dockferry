"use client";

import { useEffect } from "react";
import { Controller, useForm, type DefaultValues, type FieldValues, type Path, type Resolver } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import type { z } from "zod";
import { Loader2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Field, SwitchRow } from "./field";
import { OutboundSelect } from "./outbound-select";
import { cn } from "@/lib/utils";

export type FormFieldSpec<T> = {
  name: Path<T> & string;
  label: string;
  hint?: string;
  placeholder?: string;
  mono?: boolean;
  full?: boolean;
  /** 从这个字段开始的新分组标题 */
  section?: string;
} & (
  | { kind: "text" | "password" | "number" }
  | { kind: "textarea"; rows?: number }
  | { kind: "switch"; description?: string }
  | { kind: "select"; options: { value: string; label: string }[] }
  | { kind: "outbound"; allowBlock?: boolean }
  | { kind: "lines"; rows?: number }
);

/**
 * 通用表单对话框：按字段配置渲染，Zod 校验。
 * kind="lines" 的字段在表单里是多行文本，提交时转成字符串数组。
 */
export function FormDialog<T extends FieldValues>({
  open,
  onOpenChange,
  title,
  description,
  schema,
  defaults,
  fields,
  onSubmit,
  pending,
  submitLabel = "保存为草稿",
}: {
  open: boolean;
  onOpenChange: (v: boolean) => void;
  title: string;
  description?: string;
  schema: z.ZodType<T>;
  defaults: T;
  fields: FormFieldSpec<T>[];
  onSubmit: (v: T) => void;
  pending?: boolean;
  submitLabel?: string;
}) {
  const lineFields = fields.filter((f) => f.kind === "lines").map((f) => f.name as string);
  // lines 字段在表单内部以字符串存储
  const toForm = (v: T) => {
    const o: Record<string, unknown> = { ...v };
    for (const k of lineFields) o[k] = Array.isArray(o[k]) ? (o[k] as string[]).join("\n") : o[k];
    return o as T;
  };
  const fromForm = (v: Record<string, unknown>) => {
    const o: Record<string, unknown> = { ...v };
    for (const k of lineFields)
      if (typeof o[k] === "string")
        o[k] = (o[k] as string)
          .split(/\r?\n/)
          .map((s) => s.trim())
          .filter(Boolean);
    return o;
  };
  const resolver: Resolver<T> = async (values, ctx, opts) => {
    const inner = zodResolver(schema as never) as unknown as Resolver<T>;
    return inner(fromForm(values) as T, ctx, opts);
  };
  const form = useForm<T>({ resolver, defaultValues: toForm(defaults) as DefaultValues<T> });
  useEffect(() => {
    if (open) form.reset(toForm(defaults));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);
  const errors = form.formState.errors as Partial<Record<string, { message?: string }>>;

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[92svh] overflow-y-auto sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          {description && <DialogDescription>{description}</DialogDescription>}
        </DialogHeader>
        <form id="crud-form" className="grid gap-x-4 gap-y-5 sm:grid-cols-2" onSubmit={form.handleSubmit((v) => onSubmit(v))}>
          {fields.map((f, i) => {
            const err = errors[f.name]?.message;
            const heading = f.section ? (
              <div key={`s-${f.name}`} className={cn("text-xs font-medium tracking-wide text-muted-foreground uppercase sm:col-span-2", i > 0 && "mt-3")}>
                {f.section}
              </div>
            ) : null;
            const span = f.full || f.kind === "textarea" || f.kind === "lines" ? "sm:col-span-2" : undefined;
            if (f.kind === "switch")
              return [
                heading,
                <Controller
                  key={f.name}
                  control={form.control}
                  name={f.name}
                  render={({ field }) => (
                    <SwitchRow className={span} title={f.label} description={f.description}>
                      <Switch checked={Boolean(field.value)} onCheckedChange={field.onChange} />
                    </SwitchRow>
                  )}
                />,
              ];
            return [
              heading,
              <Field key={f.name} label={f.label} error={err} hint={f.hint} className={span}>
                {f.kind === "select" ? (
                  <Controller
                    control={form.control}
                    name={f.name}
                    render={({ field }) => (
                      <Select value={String(field.value ?? "")} onValueChange={field.onChange}>
                        <SelectTrigger className={cn("w-full", f.mono && "font-mono")}><SelectValue placeholder={f.placeholder} /></SelectTrigger>
                        <SelectContent>
                          {f.options.map((o) => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}
                        </SelectContent>
                      </Select>
                    )}
                  />
                ) : f.kind === "outbound" ? (
                  <Controller control={form.control} name={f.name} render={({ field }) => <OutboundSelect value={String(field.value ?? "")} onChange={field.onChange} allowBlock={f.allowBlock} className="w-full" />} />
                ) : f.kind === "textarea" || f.kind === "lines" ? (
                  <Textarea rows={f.rows ?? 4} className={cn(f.mono && "font-mono text-xs")} placeholder={f.placeholder} {...form.register(f.name)} />
                ) : (
                  <Input
                    type={f.kind}
                    className={cn((f.mono || f.kind === "number") && "font-mono")}
                    placeholder={f.placeholder}
                    autoComplete="off"
                    {...form.register(f.name, f.kind === "number" ? { valueAsNumber: true } : undefined)}
                  />
                )}
              </Field>,
            ];
          })}
        </form>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>取消</Button>
          <Button type="submit" form="crud-form" disabled={pending}>
            {pending && <Loader2 className="animate-spin" />} {submitLabel}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
