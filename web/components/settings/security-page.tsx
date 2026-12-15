"use client";

import { useState } from "react";
import Link from "next/link";
import { useForm } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import { Copy, KeyRound, Loader2, LogOut, Plus, Save, Trash2, Wand2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { PageHeader, Section } from "@/components/common/page-header";
import { Field, SwitchRow } from "@/components/common/field";
import { Mono } from "@/components/common/format";
import { ConfirmDialog } from "@/components/common/confirm-dialog";
import { useActionMutation } from "@/hooks/use-api";
import { useFeatures, useGatewayAvailable } from "@/hooks/queries";
import { authApi } from "@/lib/api/system";
import { qk } from "@/lib/query-keys";
import { linesToArray } from "@/schemas/common";
import { passwordChangeSchema, type AccessControl as AccessControlValue, type PasswordChange } from "@/schemas/system";
import { formatRelative } from "@/lib/utils";

function PasswordForm() {
  const form = useForm<PasswordChange>({ resolver: zodResolver(passwordChangeSchema), defaultValues: { current: "", next: "", confirm: "" } });
  const e = form.formState.errors;
  const mut = useActionMutation((v: PasswordChange) => authApi.changePassword(v.current, v.next), { success: "密码已修改，其它会话需要重新登录", onSuccess: () => form.reset() });
  return (
    <Section title="修改密码">
      <form className="space-y-3" onSubmit={form.handleSubmit((v) => mut.mutate(v))}>
        <Field label="当前密码" error={e.current?.message}><Input type="password" autoComplete="current-password" {...form.register("current")} /></Field>
        <Field label="新密码" error={e.next?.message}><Input type="password" autoComplete="new-password" {...form.register("next")} /></Field>
        <Field label="确认新密码" error={e.confirm?.message}><Input type="password" autoComplete="new-password" {...form.register("confirm")} /></Field>
        <div className="flex justify-end">
          <Button type="submit" size="sm" disabled={mut.isPending}>{mut.isPending ? <Loader2 className="animate-spin" /> : <KeyRound />} 修改密码</Button>
        </div>
      </form>
    </Section>
  );
}

function Sessions() {
  const { data } = useQuery({ queryKey: qk.auth.sessions(), queryFn: authApi.sessions });
  const kick = useActionMutation((id: string) => authApi.kick(id), { invalidate: [qk.auth.sessions()], success: "已踢出该会话" });
  return (
    <Section title="当前会话">
      <div className="divide-y">
        {data?.map((s) => (
          <div key={s.id} className="flex items-center gap-3 py-2.5 text-sm">
            <div className="min-w-0 flex-1">
              <div className="flex items-center gap-2">
                <span className="truncate">{s.userAgent}</span>
                {s.current && <Badge>当前</Badge>}
              </div>
              <div className="text-xs text-muted-foreground">
                <Mono>{s.ip}</Mono> · 登录于 {formatRelative(s.createdAt)} · 活跃 {formatRelative(s.lastSeen)}
              </div>
            </div>
            {!s.current && (
              <Button size="xs" variant="outline" onClick={() => kick.mutate(s.id)} disabled={kick.isPending}>
                <LogOut /> 踢出
              </Button>
            )}
          </div>
        ))}
      </div>
    </Section>
  );
}

function Tokens() {
  const { data } = useQuery({ queryKey: qk.auth.tokens(), queryFn: authApi.tokens });
  const [name, setName] = useState("");
  const [scope, setScope] = useState<"read" | "write">("read");
  const [secret, setSecret] = useState<string | null>(null);
  const create = useActionMutation(() => authApi.createToken(name, scope), {
    invalidate: [qk.auth.tokens()],
    onSuccess: (t) => (setSecret(t.secret), setName("")),
  });
  const revoke = useActionMutation((id: string) => authApi.revokeToken(id), { invalidate: [qk.auth.tokens()], success: "Token 已吊销" });
  return (
    <Section title="API Token" description="给脚本使用：请求头 Authorization: Bearer <token>">
      {secret && (
        <Alert className="mb-3">
          <KeyRound />
          <AlertTitle>新 Token（只显示一次）</AlertTitle>
          <AlertDescription>
            <div className="flex w-full items-center gap-2">
              <Mono className="min-w-0 flex-1 truncate text-foreground">{secret}</Mono>
              <Button size="icon-xs" variant="ghost" onClick={() => (void navigator.clipboard.writeText(secret), toast.success("已复制"))}><Copy /></Button>
            </div>
          </AlertDescription>
        </Alert>
      )}
      <form className="mb-3 flex gap-2" onSubmit={(e) => (e.preventDefault(), name.trim() && create.mutate(undefined))}>
        <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="用途，例如：备份脚本" />
        <Select value={scope} onValueChange={(v) => setScope(v as "read" | "write")}>
          <SelectTrigger className="w-28"><SelectValue /></SelectTrigger>
          <SelectContent><SelectItem value="read">只读</SelectItem><SelectItem value="write">读写</SelectItem></SelectContent>
        </Select>
        <Button type="submit" disabled={!name.trim() || create.isPending}><Plus /> 生成</Button>
      </form>
      <div className="divide-y">
        {data?.length === 0 && <p className="py-3 text-center text-xs text-muted-foreground">还没有 Token</p>}
        {data?.map((t) => (
          <div key={t.id} className="flex items-center gap-3 py-2 text-sm">
            <div className="min-w-0 flex-1">
              <div className="flex items-center gap-2">
                {t.name} <Badge variant={t.scope === "write" ? "default" : "secondary"}>{t.scope === "write" ? "读写" : "只读"}</Badge>
              </div>
              <div className="text-xs text-muted-foreground"><Mono>{t.prefix}…</Mono> · 创建于 {formatRelative(t.createdAt)} · 最近使用 {formatRelative(t.lastUsed)}</div>
            </div>
            <ConfirmDialog
              trigger={<Button size="icon-xs" variant="ghost" className="text-muted-foreground hover:text-destructive" aria-label="吊销"><Trash2 /></Button>}
              title={`吊销 Token「${t.name}」？`}
              description="使用这个 Token 的脚本会立即失效。"
              confirmLabel="吊销"
              onConfirm={() => revoke.mutateAsync(t.id)}
            />
          </div>
        ))}
      </div>
    </Section>
  );
}

function AccessControl() {
  const { data, dataUpdatedAt } = useQuery({ queryKey: qk.auth.access(), queryFn: authApi.access });
  return <AccessControlInner key={dataUpdatedAt} data={data} />;
}

function AccessControlInner({ data }: { data: AccessControlValue | undefined }) {
  const [enabled, setEnabled] = useState(data?.enabled ?? false);
  const [cidrs, setCidrs] = useState(data?.cidrs.join("\n") ?? "");
  const [rate, setRate] = useState(data?.loginRateLimit ?? 5);
  const save = useActionMutation(() => authApi.setAccess({ enabled, cidrs: linesToArray(cidrs), loginRateLimit: rate }), { invalidate: [qk.auth.access()], success: "访问限制已保存" });
  return (
    <Section title="访问来源限制" actions={<Button size="sm" onClick={() => save.mutate(undefined)} disabled={save.isPending || !data}>{save.isPending ? <Loader2 className="animate-spin" /> : <Save />} 保存</Button>}>
      <SwitchRow title="只允许以下网段访问面板" description="面板不要暴露到公网；远程访问请走 Tailscale。经 Next 或反向代理转发时，需在启动配置 trusted_proxies 中登记代理地址">
        <Switch checked={enabled} onCheckedChange={setEnabled} />
      </SwitchRow>
      <Textarea rows={4} className="mt-2 font-mono text-xs" value={cidrs} onChange={(e) => setCidrs(e.target.value)} disabled={!enabled} />
      <div className="mt-2 flex gap-1.5">
        {["192.168.50.0/24", "100.64.0.0/10"].map((c) => (
          <Button key={c} type="button" size="xs" variant="outline" disabled={!enabled || linesToArray(cidrs).includes(c)} onClick={() => setCidrs((v) => `${v.trimEnd()}\n${c}`)}>
            + {c === "100.64.0.0/10" ? "Tailscale" : "局域网"} <Mono>{c}</Mono>
          </Button>
        ))}
      </div>
      <Field label="登录失败限流（次 / 分钟）" className="mt-3 max-w-60">
        <Input type="number" className="font-mono" value={rate} onChange={(e) => setRate(Number(e.target.value))} />
      </Field>
    </Section>
  );
}

export function SecurityPage({ embedded }: { embedded?: boolean } = {}) {
  const gateway = useGatewayAvailable();
  // Token 与访问控制在网关就绪前单独放开（overview.features 含 security）
  const features = useFeatures();
  const security = gateway || features.has("security");
  return (
    <>
      {!embedded && (
        <PageHeader title="安全" description={security ? "密码、会话、Token 与访问限制" : "管理员密码与会话"} />
      )}
      <div className="grid gap-5 lg:grid-cols-2">
        <PasswordForm />
        <Sessions />
        {security && <>
          <Tokens />
          <AccessControl />
        </>}
        {gateway && <>
          <Section title="初始化向导">
            <div className="flex items-center gap-4">
              <p className="flex-1 text-muted-foreground">重新设置密码、网络与 DNS 预设。</p>
              <Button variant="outline" asChild>
                <Link href="/setup?rerun=1"><Wand2 /> 重新运行</Link>
              </Button>
            </div>
          </Section>
        </>}
      </div>
    </>
  );
}
