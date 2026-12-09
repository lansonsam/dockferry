"use client";

import { useState } from "react";
import { Loader2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Textarea } from "@/components/ui/textarea";
import { useDraftMutation } from "@/hooks/use-api";
import { nodesApi } from "@/lib/api/proxies";
import { qk } from "@/lib/query-keys";
import type { NodeImportResult } from "@/schemas/node";

const SAMPLE = [
  "vless://5e8a1c3f-0000-4000-8000-1234567890ab@sg3.example.net:443?security=reality&sni=www.apple.com&pbk=jNXHt1yRo0vDuchQlIP6Z0ZvjT3KtzVI-T4E7RoLJS0&sid=0123abcd&flow=xtls-rprx-vision#新加坡 03 · Reality",
  "trojan://secret-pass@jp9.example.net:443?sni=jp9.example.net#日本 09 · Trojan",
  "hysteria2://hy2pass@hk9.example.net:8443?sni=hk9.example.net#香港 09 · Hy2",
].join("\n");

/** 粘贴分享链接或 base64 批量导入 */
export function NodeImportDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (v: boolean) => void }) {
  const [text, setText] = useState("");
  const [result, setResult] = useState<NodeImportResult | null>(null);
  const mut = useDraftMutation((t: string) => nodesApi.import(t), {
    invalidate: [qk.nodes.all],
    success: (r) => `导入完成：新增 ${r.added} 个，跳过 ${r.skipped} 个`,
    silent: false,
    onSuccess: (r) => {
      setResult(r);
      if (r.errors.length === 0) {
        setText("");
        onOpenChange(false);
      }
    },
  });

  return (
    <Dialog
      open={open}
      onOpenChange={(v) => {
        if (!v) setResult(null);
        onOpenChange(v);
      }}
    >
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>导入节点</DialogTitle>
          <DialogDescription>
            每行一个分享链接（vmess / vless / trojan / ss / hysteria2 / tuic / anytls / socks / http），或直接粘贴 base64 订阅内容
          </DialogDescription>
        </DialogHeader>
        <Textarea
          value={text}
          onChange={(e) => setText(e.target.value)}
          rows={9}
          className="font-mono text-xs"
          placeholder={SAMPLE}
        />
        {result && result.errors.length > 0 && (
          <div className="max-h-28 overflow-auto rounded-md border p-2 font-mono text-xs text-muted-foreground">
            {result.errors.map((e) => (
              <div key={e}>{e}</div>
            ))}
          </div>
        )}
        <DialogFooter className="sm:justify-between">
          <Button variant="ghost" size="sm" onClick={() => setText(SAMPLE)}>
            填入示例
          </Button>
          <div className="flex gap-2">
            <Button variant="outline" onClick={() => onOpenChange(false)}>
              取消
            </Button>
            <Button onClick={() => mut.mutate(text)} disabled={!text.trim() || mut.isPending}>
              {mut.isPending && <Loader2 className="animate-spin" />} 导入
            </Button>
          </div>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
