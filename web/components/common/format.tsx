import { cn, formatBytes, formatDuration, formatSpeed } from "@/lib/utils";

/** 等宽 + tabular-nums：IP、域名、端口、JSON 统一用它 */
export function Mono({ className, ...props }: React.ComponentProps<"span">) {
  return <span className={cn("font-mono text-[0.92em] tabular-nums", className)} {...props} />;
}

export function ByteText({ bytes, className }: { bytes: number; className?: string }) {
  return <Mono className={className}>{formatBytes(bytes)}</Mono>;
}

export function SpeedText({
  bps,
  className,
  direction,
}: {
  bps: number;
  className?: string;
  direction?: "up" | "down";
}) {
  return (
    <Mono
      className={cn(
        bps === 0 && "text-muted-foreground",
        direction === "up" && bps > 0 && "text-chart-up",
        direction === "down" && bps > 0 && "text-chart-down",
        className,
      )}
    >
      {direction === "up" ? "↑ " : direction === "down" ? "↓ " : ""}
      {formatSpeed(bps)}
    </Mono>
  );
}

export function DurationText({ seconds, className }: { seconds: number; className?: string }) {
  return <Mono className={className}>{formatDuration(seconds)}</Mono>;
}
