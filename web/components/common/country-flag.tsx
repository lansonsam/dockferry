"use client";

import { useMemo, useState } from "react";
import * as AllFlags from "country-flag-icons/react/3x2";
import type { FlagComponent } from "country-flag-icons/react/3x2";
import { Check, ChevronsUpDown, Globe, Search } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { REGIONS, normalizeRegion, regionOf } from "@/schemas/node";
import { cn } from "@/lib/utils";

/** 全球全部 ISO 3166-1 alpha-2 国家/地区 SVG 国旗（257 个，全部本地打包，不依赖 CDN 或 Emoji 字体） */
const FLAGS: Record<string, FlagComponent> = Object.fromEntries(
  Object.entries(AllFlags).filter(([k, v]) => /^[A-Z]{2}$/.test(k) && typeof v === "function"),
) as Record<string, FlagComponent>;

const POPULAR = Object.keys(REGIONS).filter((k) => Boolean(FLAGS[k]));
const POPULAR_SET = new Set(POPULAR);

/** 全部 257 个国家/地区代码：热门地区置顶，其余按字母序排列 */
export const ALL_REGION_CODES: readonly string[] = [
  ...POPULAR,
  ...Object.keys(FLAGS)
    .filter((k) => !POPULAR_SET.has(k))
    .sort(),
];

/** 圆角小国旗；未知地区显示地球图标 */
export function CountryFlag({
  code,
  className,
  withName,
}: {
  code: string | null | undefined;
  className?: string;
  withName?: boolean;
}) {
  const resolved = normalizeRegion(code);
  const Flag = FLAGS[resolved];
  const name = regionOf(resolved).name;
  const flag = Flag ? (
    <Flag
      title={name}
      className={cn("inline-block h-3 w-[18px] shrink-0 rounded-[3px] shadow-[0_0_0_1px_var(--border)]", className)}
    />
  ) : (
    <Globe aria-label={name} className={cn("inline-block size-3.5 shrink-0 text-muted-foreground", className)} />
  );
  if (!withName) return flag;
  return (
    <span className="inline-flex items-center gap-1.5">
      {flag}
      <span>{name}</span>
    </span>
  );
}

/** 带实时搜索的全部国家/地区国旗选择器（支持按中文名、英文名或 2 位 ISO 代码搜索） */
export function RegionPicker({
  value,
  onChange,
  placeholder = "未知地区",
  className,
}: {
  value: string;
  onChange: (code: string) => void;
  placeholder?: string;
  className?: string;
}) {
  const [open, setOpen] = useState(false);
  const [kw, setKw] = useState("");

  const items = useMemo(() => {
    const q = kw.trim().toLowerCase();
    const list = ALL_REGION_CODES.map((code) => {
      const info = regionOf(code);
      return { code, name: info.name, en: info.en ?? "" };
    });
    if (!q) return list;
    return list.filter(
      (it) =>
        it.code.toLowerCase().includes(q) ||
        it.name.toLowerCase().includes(q) ||
        it.en.toLowerCase().includes(q),
    );
  }, [kw]);

  const current = normalizeRegion(value);

  return (
    <Popover
      open={open}
      onOpenChange={(v) => {
        setOpen(v);
        if (!v) setKw("");
      }}
    >
      <PopoverTrigger asChild>
        <Button
          type="button"
          variant="outline"
          role="combobox"
          aria-expanded={open}
          className={cn("w-full justify-between px-3 font-normal", className)}
        >
          <span className="flex min-w-0 items-center gap-2 truncate">
            <CountryFlag code={current} />
            <span className="truncate">{current ? `${regionOf(current).name} (${current})` : placeholder}</span>
          </span>
          <ChevronsUpDown className="ml-1 size-3.5 shrink-0 text-muted-foreground" />
        </Button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-72 p-2">
        <div className="relative mb-2">
          <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            value={kw}
            onChange={(e) => setKw(e.target.value)}
            placeholder="搜国家/地区名或代码（如 JP）"
            className="h-8 pl-8 text-xs"
            autoFocus
          />
        </div>
        <div className="max-h-64 overflow-y-auto pr-0.5">
          {!kw.trim() && (
            <button
              type="button"
              onClick={() => {
                onChange("");
                setOpen(false);
              }}
              className={cn(
                "flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-xs transition-colors hover:bg-accent",
                !current && "bg-accent/70 font-medium",
              )}
            >
              <CountryFlag code="" />
              <span className="flex-1 truncate text-muted-foreground">{placeholder}</span>
              {!current && <Check className="size-3.5 text-foreground" />}
            </button>
          )}
          {items.length === 0 ? (
            <p className="py-6 text-center text-xs text-muted-foreground">没有匹配的国家或地区</p>
          ) : (
            items.map((it) => {
              const selected = current === it.code;
              return (
                <button
                  key={it.code}
                  type="button"
                  onClick={() => {
                    onChange(it.code);
                    setOpen(false);
                  }}
                  className={cn(
                    "flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-xs transition-colors hover:bg-accent",
                    selected && "bg-accent/70 font-medium",
                  )}
                >
                  <CountryFlag code={it.code} />
                  <span className="min-w-0 flex-1 truncate">{it.name}</span>
                  <span className="font-mono text-[10px] text-muted-foreground">{it.code}</span>
                  {selected && <Check className="size-3.5 shrink-0 text-foreground" />}
                </button>
              );
            })
          )}
        </div>
      </PopoverContent>
    </Popover>
  );
}
