import { cn } from "@/lib/utils";

export type Status =
  | "running"
  | "exited"
  | "restarting"
  | "paused"
  | "created"
  | "ok"
  | "warning"
  | "error"
  | "idle";

const STYLE: Record<Status, { dot: string; label: string; pulse?: boolean }> = {
  running: { dot: "bg-success", label: "运行中" },
  ok: { dot: "bg-success", label: "正常" },
  exited: { dot: "bg-muted-foreground/60", label: "已停止" },
  created: { dot: "bg-muted-foreground/60", label: "已创建" },
  idle: { dot: "bg-muted-foreground/60", label: "未连接" },
  paused: { dot: "bg-warning", label: "已暂停" },
  restarting: { dot: "bg-warning", label: "重启中", pulse: true },
  warning: { dot: "bg-warning", label: "警告", pulse: true },
  error: { dot: "bg-destructive", label: "错误" },
};

/** 运行状态：圆点 + 文字 */
export function StatusBadge({
  status,
  label,
  className,
  hideLabel,
}: {
  status: Status;
  label?: string;
  className?: string;
  hideLabel?: boolean;
}) {
  const s = STYLE[status];
  return (
    <span className={cn("inline-flex items-center gap-1.5 text-xs whitespace-nowrap", className)}>
      <span className="relative flex size-2">
        {s.pulse && <span className={cn("absolute inline-flex size-full animate-ping rounded-full opacity-70", s.dot)} />}
        <span className={cn("relative inline-flex size-2 rounded-full", s.dot)} />
      </span>
      {!hideLabel && <span className="text-muted-foreground">{label ?? s.label}</span>}
    </span>
  );
}
