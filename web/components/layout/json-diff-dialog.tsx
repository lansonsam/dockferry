"use client";

import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { CodeDiff } from "@/components/common/code-editor";

/** Monaco diff 视图，显示 sing-box 配置改动 */
export function JsonDiffDialog({
  open,
  onOpenChange,
  title = "配置差异",
  description,
  before,
  after,
  children,
  footer,
}: {
  open: boolean;
  onOpenChange: (v: boolean) => void;
  title?: string;
  description?: React.ReactNode;
  before: string;
  after: string;
  children?: React.ReactNode;
  footer?: React.ReactNode;
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[92svh] flex-col gap-3 sm:max-w-6xl">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description ?? "左侧为当前运行的配置，右侧为应用后的配置"}</DialogDescription>
        </DialogHeader>
        {children}
        <div className="min-h-0 flex-1">{open && <CodeDiff original={before} modified={after} height="min(60svh, 640px)" />}</div>
        {footer}
      </DialogContent>
    </Dialog>
  );
}
