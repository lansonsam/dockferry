import { CN, DE, GB, HK, JP, KR, SG, TW, US, type FlagComponent } from "country-flag-icons/react/3x2";
import { Globe } from "lucide-react";
import { regionOf } from "@/schemas/node";
import { cn } from "@/lib/utils";

/** 只引入用到的地区，SVG 本地打包（country-flag-icons），不依赖 emoji 字体或 CDN */
const FLAGS: Record<string, FlagComponent> = {
  CN,
  DE,
  GB,
  HK,
  JP,
  KR,
  SG,
  TW,
  US,
};

/** 圆角小国旗；未知地区显示地球图标 */
export function CountryFlag({ code, className, withName }: { code: string | null | undefined; className?: string; withName?: boolean }) {
  const key = (code ?? "").toUpperCase();
  const Flag = FLAGS[key];
  const name = regionOf(key).name;
  const flag = Flag ? (
    <Flag title={name} className={cn("inline-block h-3 w-[18px] shrink-0 rounded-[3px] shadow-[0_0_0_1px_var(--border)]", className)} />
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
