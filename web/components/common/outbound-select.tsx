"use client";

import { Ban, ArrowRightLeft, Route, Layers } from "lucide-react";
import { Select, SelectContent, SelectGroup, SelectItem, SelectLabel, SelectSeparator, SelectTrigger, SelectValue } from "@/components/ui/select";
import { useGroups } from "@/hooks/queries";
import { cn } from "@/lib/utils";

/** 出站标签：代理 = 主色、直连 = 灰、拦截 = 红 */
export function OutboundTag({ value, className }: { value: string; className?: string }) {
  // 黑白灰：代理 = 实心（前景色），直连 = 灰底，拦截 = 描边 + 删除线
  const tone =
    value === "block"
      ? "border border-border text-muted-foreground line-through"
      : value === "direct" || value === "rule"
        ? "bg-muted text-muted-foreground"
        : "bg-foreground text-background";
  const label = value === "block" ? "拦截" : value === "direct" ? "直连" : value === "rule" ? "跟随规则" : value;
  return (
    <span className={cn("inline-flex h-6 items-center rounded-md px-2 text-xs font-medium whitespace-nowrap", tone, className)}>
      {label}
    </span>
  );
}

/** 统一的出站选择器（策略组 / direct / block，可选“跟随规则”） */
export function OutboundSelect({
  value,
  onChange,
  allowRule = false,
  allowBlock = true,
  className,
  size = "default",
  disabled,
  id,
}: {
  value: string;
  onChange: (v: string) => void;
  allowRule?: boolean;
  allowBlock?: boolean;
  className?: string;
  size?: "sm" | "default";
  disabled?: boolean;
  id?: string;
}) {
  const { data: groups } = useGroups();
  return (
    <Select value={value} onValueChange={onChange} disabled={disabled}>
      <SelectTrigger id={id} size={size} className={cn("min-w-36", className)}>
        <SelectValue placeholder="选择出站" />
      </SelectTrigger>
      <SelectContent>
        {allowRule && (
          <>
            <SelectItem value="rule">
              <Route className="text-muted-foreground" /> 跟随规则
            </SelectItem>
            <SelectSeparator />
          </>
        )}
        <SelectGroup>
          <SelectLabel>策略组</SelectLabel>
          {(groups ?? []).map((g) => (
            <SelectItem key={g.id} value={g.tag}>
              <Layers className="text-muted-foreground" /> {g.tag}
            </SelectItem>
          ))}
          {value && !["rule", "direct", "block"].includes(value) && groups && !groups.some((g) => g.tag === value) && (
            <SelectItem value={value}>
              <Layers className="text-muted-foreground" /> {value}（不存在）
            </SelectItem>
          )}
        </SelectGroup>
        <SelectSeparator />
        <SelectItem value="direct">
          <ArrowRightLeft className="text-muted-foreground" /> 直连 direct
        </SelectItem>
        {allowBlock && (
          <SelectItem value="block">
            <Ban className="text-muted-foreground" /> 拦截 block
          </SelectItem>
        )}
      </SelectContent>
    </Select>
  );
}
