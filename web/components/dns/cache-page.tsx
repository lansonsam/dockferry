"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Database, Search, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { PageHeader, StatCard } from "@/components/common/page-header";
import { Mono } from "@/components/common/format";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { EmptyState, QueryState } from "@/components/common/empty-state";
import { useActionMutation } from "@/hooks/use-api";
import { dnsApi } from "@/lib/api/dns";
import { qk } from "@/lib/query-keys";
import { formatBytes, formatNumber, formatPercent } from "@/lib/utils";

export function DnsCachePage({ embedded }: { embedded?: boolean } = {}) {
  const [input, setInput] = useState("");
  const [q, setQ] = useState("");
  const cache = useQuery({ queryKey: qk.dns.cache(q), queryFn: () => dnsApi.cache(q) });
  const stats = useQuery({ queryKey: qk.dns.stats(), queryFn: dnsApi.stats });
  const clear = useActionMutation((domain?: string) => dnsApi.clearCache(domain), {
    invalidate: [["dns", "cache"], qk.dns.stats()],
    success: (_, d) => (d ? `已清除 ${d} 的缓存` : "DNS 缓存已清空"),
  });
  const clearBtn = (
    <ConfirmDialog
      trigger={<Button variant="destructive" size="sm"><Trash2 /> 清空缓存</Button>}
      title="清空全部 DNS 缓存？"
      description="之后的查询会重新请求上游，短时间内解析会变慢。"
      confirmLabel="清空"
      onConfirm={() => clear.mutateAsync(undefined)}
    />
  );

  return (
    <>
      {!embedded ? (
        <PageHeader title="缓存" description="清除操作立即生效" actions={clearBtn} />
      ) : (
        <div className="mb-4 flex flex-wrap items-center justify-between gap-2">
          <p className="text-sm text-muted-foreground">查看或清除 DNS 缓存，清除操作立即生效</p>
          {clearBtn}
        </div>
      )}
      <div className="mb-8 grid gap-5 sm:grid-cols-4">
        <StatCard label="缓存条目" value={cache.data ? formatNumber(cache.data.total) : "—"} />
        <StatCard label="命中率" value={cache.data ? formatPercent(cache.data.hitRate) : "—"} />
        <StatCard label="内存占用" value={cache.data ? formatBytes(cache.data.memoryBytes) : "—"} />
        <StatCard label="平均解析耗时" value={stats.data ? `${stats.data.avgLatencyMs} ms` : "—"} />
      </div>
      <form className="mb-3 flex gap-2" onSubmit={(e) => (e.preventDefault(), setQ(input.trim()))}>
        <div className="relative w-full sm:w-80">
          <Search className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
          <Input data-page-search value={input} onChange={(e) => setInput(e.target.value)} placeholder="按域名查询缓存" className="pl-8 font-mono" />
        </div>
        <Button type="submit" variant="outline">查询</Button>
      </form>
      <QueryState query={{ ...cache, data: cache.data?.entries }} empty={<EmptyState icon={Database} title={q ? `没有 ${q} 的缓存` : "缓存为空"} />}>
        {(entries) => (
          <div className="overflow-hidden rounded-xl border bg-card">
            <Table className="text-sm">
              <TableHeader>
                <TableRow>
                  <TableHead>域名</TableHead>
                  <TableHead>类型</TableHead>
                  <TableHead>应答</TableHead>
                  <TableHead>剩余 TTL</TableHead>
                  <TableHead className="hidden sm:table-cell">命中</TableHead>
                  <TableHead className="w-10" />
                </TableRow>
              </TableHeader>
              <TableBody>
                {entries.map((e) => (
                  <TableRow key={`${e.domain}-${e.type}`}>
                    <TableCell><Mono>{e.domain}</Mono></TableCell>
                    <TableCell><Badge variant="secondary" className="font-mono text-xs">{e.type}</Badge></TableCell>
                    <TableCell><Mono className="text-muted-foreground">{e.answer}</Mono></TableCell>
                    <TableCell><Mono>{e.ttl}s</Mono></TableCell>
                    <TableCell className="hidden sm:table-cell"><Mono>{formatNumber(e.hits)}</Mono></TableCell>
                    <TableCell>
                      <Button size="icon-xs" variant="ghost" aria-label="清除" onClick={() => clear.mutate(e.domain)}><Trash2 /></Button>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        )}
      </QueryState>
    </>
  );
}
