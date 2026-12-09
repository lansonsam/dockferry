"use client";

import { useState } from "react";
import { useSearchParams } from "next/navigation";
import { useForm } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { z } from "zod";
import { Loader2, LockKeyhole } from "lucide-react";
import { LogoMark } from "@/components/brand/logo";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { login } from "@/lib/api/system";
import { USE_MOCK } from "@/lib/api/client";

const schema = z.object({ password: z.string().min(1, "请输入密码") });

export function LoginForm() {
  const params = useSearchParams();
  const [error, setError] = useState<string | null>(null);
  const form = useForm({ resolver: zodResolver(schema), defaultValues: { password: "" } });

  const onSubmit = form.handleSubmit(async ({ password }) => {
    setError(null);
    try {
      await login(password);
      const next = params.get("next");
      const target = next?.startsWith("/") && !next.startsWith("//") ? new URL(next, window.location.origin) : null;
      window.location.assign(target?.origin === window.location.origin ? target.href : "/");
    } catch (e) {
      setError((e as Error).message);
    }
  });

  return (
    <div className="w-full max-w-sm">
      <div className="mb-8 flex flex-col items-center gap-3 text-center">
        <div className="flex size-12 items-center justify-center rounded-xl bg-foreground text-background">
          <LogoMark className="size-7" />
        </div>
        <div>
          <h1 className="text-lg font-semibold">DockFerry</h1>
          <p className="text-sm text-muted-foreground">容器代理网关</p>
        </div>
      </div>
      <form onSubmit={onSubmit} className="space-y-4 rounded-xl border bg-card p-6">
        <div className="space-y-2">
          <Label htmlFor="password">密码</Label>
          <div className="relative">
            <LockKeyhole className="pointer-events-none absolute top-1/2 left-2.5 size-4 -translate-y-1/2 text-muted-foreground" />
            <Input id="password" type="password" autoComplete="current-password" autoFocus className="pl-8" {...form.register("password")} />
          </div>
          {form.formState.errors.password && <p className="text-xs text-destructive">{form.formState.errors.password.message}</p>}
          {error && <p className="text-xs text-destructive">{error}</p>}
        </div>
        <Button type="submit" className="w-full" disabled={form.formState.isSubmitting}>
          {form.formState.isSubmitting && <Loader2 className="animate-spin" />}
          登录
        </Button>
        {USE_MOCK && <p className="text-center text-xs text-muted-foreground">Mock 模式：密码为 <span className="font-mono">admin</span></p>}
      </form>
      <p className="mt-6 text-center text-xs text-muted-foreground">仅限局域网 / Tailscale 访问</p>
    </div>
  );
}
