import { cn } from "@/lib/utils";

/**
 * DockFerry 图形标：一艘渡轮载着集装箱（容器）。
 * 只用 currentColor，暗色 / 亮色下都跟随文字颜色。
 */
export function LogoMark({ className, title = "DockFerry" }: { className?: string; title?: string }) {
  return (
    <svg viewBox="0 0 32 32" fill="none" xmlns="http://www.w3.org/2000/svg" role="img" aria-label={title} className={cn("size-6", className)}>
      {/* 集装箱 */}
      <rect x="7" y="9" width="8" height="6" rx="1" fill="currentColor" />
      <rect x="17" y="9" width="8" height="6" rx="1" fill="currentColor" opacity="0.55" />
      <rect x="12" y="3" width="8" height="5" rx="1" fill="currentColor" opacity="0.8" />
      {/* 船体 */}
      <path d="M3 17h26l-3.6 6.2a2 2 0 0 1-1.73 1H8.33a2 2 0 0 1-1.73-1L3 17Z" fill="currentColor" />
      {/* 水面 */}
      <path d="M3 28.5c2.2 0 2.2-1.5 4.3-1.5s2.2 1.5 4.3 1.5 2.2-1.5 4.4-1.5 2.2 1.5 4.3 1.5 2.2-1.5 4.3-1.5 2.2 1.5 4.4 1.5" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
    </svg>
  );
}

/** 图形标 + 字标 */
export function Logo({ className, markClassName }: { className?: string; markClassName?: string }) {
  return (
    <span className={cn("inline-flex items-center gap-2", className)}>
      <LogoMark className={markClassName} />
      <span className="text-[1.05em] font-semibold tracking-tight">DockFerry</span>
    </span>
  );
}
