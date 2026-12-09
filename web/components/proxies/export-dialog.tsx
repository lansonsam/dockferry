"use client";

import { useEffect, useState } from "react";
import QRCode from "qrcode";
import { Copy } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Textarea } from "@/components/ui/textarea";
import { nodesApi } from "@/lib/api/proxies";

/** 导出分享链接 + 二维码 */
export function ExportDialog({ ids, open, onOpenChange }: { ids: string[]; open: boolean; onOpenChange: (v: boolean) => void }) {
  const [links, setLinks] = useState<string[]>([]);
  const [qrs, setQrs] = useState<string[]>([]);

  useEffect(() => {
    if (!open || ids.length === 0) return;
    let cancelled = false;
    void nodesApi.shareLinks(ids).then(async (l) => {
      if (cancelled) return;
      setLinks(l);
      const codes = await Promise.all(l.slice(0, 6).map((x) => QRCode.toDataURL(x, { margin: 1, width: 220 })));
      if (!cancelled) setQrs(codes);
    });
    return () => {
      cancelled = true;
    };
  }, [open, ids]);

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[92svh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>导出 {ids.length} 个节点</DialogTitle>
          <DialogDescription>分享链接包含密钥，请勿公开</DialogDescription>
        </DialogHeader>
        <Textarea readOnly rows={6} value={links.join("\n")} className="font-mono text-xs" />
        <div className="flex gap-2">
          <Button
            variant="outline"
            size="sm"
            onClick={() => {
              void navigator.clipboard.writeText(links.join("\n"));
              toast.success("已复制分享链接");
            }}
          >
            <Copy /> 复制全部
          </Button>
          <Button
            variant="outline"
            size="sm"
            onClick={() => {
              void navigator.clipboard.writeText(btoa(unescape(encodeURIComponent(links.join("\n")))));
              toast.success("已复制 base64 订阅内容");
            }}
          >
            <Copy /> 复制为 base64
          </Button>
        </div>
        {qrs.length > 0 && (
          <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
            {qrs.map((src, i) => (
              <figure key={i} className="rounded-lg border bg-white p-2">
                {/* eslint-disable-next-line @next/next/no-img-element */}
                <img src={src} alt={`节点二维码 ${i + 1}`} className="w-full" />
              </figure>
            ))}
          </div>
        )}
        {links.length > 6 && <p className="text-xs text-muted-foreground">只显示前 6 个节点的二维码</p>}
      </DialogContent>
    </Dialog>
  );
}
