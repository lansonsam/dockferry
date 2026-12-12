"use client";

import { useEffect, useState } from "react";
import { useRouter, useSearchParams } from "next/navigation";
import { useForm } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { useMutation, useQuery } from "@tanstack/react-query";
import { toast } from "sonner";
import {
  AlertTriangle,
  ArrowLeft,
  ArrowRight,
  Boxes,
  Check,
  CheckCircle2,
  ClipboardCheck,
  Globe,
  KeyRound,
  Loader2,
  Network,
  PartyPopper,
  RefreshCw,
  Rss,
  Stethoscope,
  XCircle,
} from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { Checkbox } from "@/components/ui/checkbox";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Skeleton } from "@/components/ui/skeleton";
import { Logo, LogoMark } from "@/components/brand/logo";
import { Field, SwitchRow } from "@/components/common/field";
import { Mono } from "@/components/common/format";
import { StatusBadge } from "@/components/common/status-badge";
import { setupApi } from "@/lib/api/setup";
import { ApiError } from "@/lib/api/client";
import { ErrorState } from "@/components/common/empty-state";
import { containersApi } from "@/lib/api/containers";
import { PROXY_NETWORK } from "@/lib/brand";
import { runSetup, type SetupOutcome, type StepReport } from "@/lib/setup-plan";
import {
  setupNetworkSchema,
  setupPasswordSchema,
  type DatabaseChoice,
  type DnsPreset,
  type SetupStatus,
  type EnvCheck,
  type SetupNetwork,
  type SetupPassword,
} from "@/schemas/setup";
import { cn } from "@/lib/utils";

const STEPS = [
  { key: "welcome", label: "欢迎", icon: LogoMark },
  { key: "password", label: "密码", icon: KeyRound },
  { key: "check", label: "环境检查", icon: Stethoscope },
  { key: "network", label: "代理网络", icon: Network },
  { key: "source", label: "订阅 / 节点", icon: Rss },
  { key: "dns", label: "DNS", icon: Globe },
  { key: "containers", label: "容器", icon: Boxes },
  { key: "summary", label: "确认", icon: ClipboardCheck },
] as const;

const DEFAULT_NETWORK: SetupNetwork = { name: PROXY_NETWORK, subnet: "172.30.0.0/24", gateway: "172.30.0.1" };

function StepHeader({ icon: Icon, title, description }: { icon: React.ComponentType<{ className?: string }>; title: string; description: string }) {
  return (
    <div className="mb-8 flex flex-col items-center text-center">
      <div className="mb-5 flex size-16 items-center justify-center rounded-2xl border bg-muted/50">
        <Icon className="size-8" />
      </div>
      <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
      <p className="mt-2 text-muted-foreground">{description}</p>
    </div>
  );
}

function CheckIcon({ status }: { status: EnvCheck["status"] }) {
  if (status === "pass") return <CheckCircle2 className="size-5 shrink-0 text-success" />;
  if (status === "warn") return <AlertTriangle className="size-5 shrink-0 text-warning" />;
  return <XCircle className="size-5 shrink-0 text-destructive" />;
}

export function SetupWizard() {
  // 页面真正挂载后才领取，避免 Next 预取链接时占用向导。
  const status = useQuery({
    queryKey: ["setup", "claim"],
    queryFn: setupApi.claim,
    gcTime: 0,
    retry: false,
    refetchOnReconnect: false,
  });
  if (status.error instanceof ApiError && status.error.code === "SETUP_IN_PROGRESS") {
    return (
      <main className="mx-auto max-w-lg px-6 py-16 text-center">
        <StepHeader icon={KeyRound} title="当前正在初始化，禁止访问" description="请回到最先打开向导的浏览器继续操作。如果已关闭，请在凭证过期后重试（最长 15 分钟）。" />
        <Button variant="outline" onClick={() => window.location.reload()}>重新访问</Button>
      </main>
    );
  }
  if (!status.data) {
    return (
      <main className="mx-auto max-w-lg px-6 py-16">
        {status.error ? <ErrorState error={status.error} onRetry={() => void status.refetch()} /> : <Skeleton className="h-32" />}
      </main>
    );
  }
  return status.data.panelOnly ? (
    <PanelSetup initialized={status.data.initialized} database={status.data.database} />
  ) : (
    <GatewaySetup adminExists={status.data.initialized} database={status.data.database} />
  );
}

type DbStatus = SetupStatus["database"];

// 数据库选择：SQLite（数据目录里的文件，默认）或 PostgreSQL（填连接串）。
// 环境变量 DOCKFERRY_DB_* 已固定时只显示，不能改。初始化后不能在面板里切换。
function DatabasePicker({ status, value, onChange }: { status: DbStatus; value: DatabaseChoice; onChange: (v: DatabaseChoice) => void }) {
  if (status?.locked) {
    return (
      <div className="rounded-lg border bg-muted/40 px-4 py-3 text-sm">
        数据库：<span className="font-medium">{status.driver === "postgres" ? "PostgreSQL" : "SQLite"}</span>
        <span className="text-muted-foreground">（已由环境变量指定）</span>
      </div>
    );
  }
  const options = [
    { v: "sqlite", title: "SQLite", desc: "数据目录里的单个文件，无需额外服务" },
    { v: "postgres", title: "PostgreSQL", desc: "使用已有的 PostgreSQL 实例" },
  ] as const;
  return (
    <div className="space-y-3">
      <div className="text-sm font-medium">数据库</div>
      <div className="grid grid-cols-2 gap-3">
        {options.map((o) => (
          <button
            key={o.v}
            type="button"
            onClick={() => onChange({ ...value, driver: o.v })}
            className={cn(
              "rounded-lg border p-3 text-left transition-colors",
              value.driver === o.v ? "border-foreground ring-1 ring-foreground" : "hover:border-foreground/30",
            )}
          >
            <div className="flex items-center justify-between text-sm font-medium">
              {o.title}
              {value.driver === o.v && <Check className="size-4" />}
            </div>
            <div className="mt-1 text-xs text-muted-foreground">{o.desc}</div>
          </button>
        ))}
      </div>
      {value.driver === "postgres" && (
        <Field label="连接串" htmlFor="db-dsn" hint="格式：postgres://用户名:密码@主机:5432/数据库名；保存在数据目录，不会出现在日志和接口里">
          {/* 连接串里有密码，按密码框处理，避免明文显示和浏览器自动填充 */}
          <Input id="db-dsn" type="password" autoComplete="off" className="font-mono" value={value.dsn} onChange={(e) => onChange({ ...value, dsn: e.target.value })} />
        </Field>
      )}
    </div>
  );
}

function dbChoiceError(status: DbStatus, v: DatabaseChoice): string | null {
  if (status?.locked || v.driver === "sqlite") return null;
  return /^postgres(ql)?:\/\/./.test(v.dsn.trim()) ? null : "请填写 postgres:// 开头的连接串";
}

function dbChoicePayload(status: DbStatus, v: DatabaseChoice): DatabaseChoice | null {
  if (status?.locked) return null;
  return v.driver === "sqlite" ? { driver: "sqlite", dsn: "" } : { driver: "postgres", dsn: v.dsn.trim() };
}

function PanelSetup({ initialized, database }: { initialized: boolean; database: DbStatus }) {
  const form = useForm<SetupPassword>({ resolver: zodResolver(setupPasswordSchema), defaultValues: { password: "", confirm: "" } });
  const [db, setDb] = useState<DatabaseChoice>({ driver: "sqlite", dsn: "" });
  const dbError = dbChoiceError(database, db);
  const complete = useMutation({
    mutationFn: (password: string) => setupApi.completePanel(password, dbChoicePayload(database, db)),
    onSuccess: () => window.location.assign("/"),
  });
  return (
    <main className="mx-auto max-w-lg px-6 py-16">
      <StepHeader icon={KeyRound} title="初始化面板" description="当前仅创建管理员账号，不会配置 Docker、透明代理或 DNS。" />
      {initialized ? (
        <div className="text-center"><Button asChild><a href="/settings/security">前往安全设置</a></Button></div>
      ) : (
        <form className="mx-auto max-w-sm space-y-5 rounded-xl border bg-card p-6" onSubmit={form.handleSubmit(({ password }) => !dbError && complete.mutate(password))}>
          <Field label="管理员密码" htmlFor="panel-password" error={form.formState.errors.password?.message}>
            <Input id="panel-password" type="password" autoComplete="new-password" autoFocus {...form.register("password")} />
          </Field>
          <Field label="确认密码" htmlFor="panel-confirm" error={form.formState.errors.confirm?.message}>
            <Input id="panel-confirm" type="password" autoComplete="new-password" {...form.register("confirm")} />
          </Field>
          <DatabasePicker status={database} value={db} onChange={setDb} />
          {dbError && db.dsn && <p className="text-sm text-destructive">{dbError}</p>}
          {complete.error && <p role="alert" className="text-sm text-destructive">{complete.error.message}</p>}
          <Button type="submit" className="w-full" disabled={complete.isPending || !!dbError}>
            {complete.isPending && <Loader2 className="animate-spin" />} 创建管理员并进入面板
          </Button>
        </form>
      )}
    </main>
  );
}

// 完整向导：「密码」步骤就创建管理员并登录，后面的步骤都调用登录后的普通接口；
// 最后一步由 runSetup 依次导入节点、建策略组和分流规则、配置 DNS、应用配置、容器加入（见 lib/setup-plan.ts）。
function GatewaySetup({ adminExists = false, database }: { adminExists?: boolean; database?: DbStatus }) {
  const router = useRouter();
  const rerun = useSearchParams().get("rerun") === "1";
  const [step, setStep] = useState(0);
  const [adminReady, setAdminReady] = useState(adminExists);
  const [db, setDb] = useState<DatabaseChoice>({ driver: "sqlite", dsn: "" });
  const dbError = dbChoiceError(database, db);
  const [network, setNetwork] = useState<SetupNetwork>(DEFAULT_NETWORK);
  const [networkCreated, setNetworkCreated] = useState(false);
  const [sourceTab, setSourceTab] = useState<"sub" | "links">("sub");
  const [sub, setSub] = useState({ name: "", url: "" });
  const [links, setLinks] = useState("");
  // FakeIP 默认关：和透明代理的组合在实机上还没验收，需要时在 DNS 页打开。
  const [dns, setDns] = useState<{ preset: DnsPreset; adblock: boolean; fakeip: boolean }>({ preset: "domestic_first", adblock: true, fakeip: false });
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [progress, setProgress] = useState<StepReport[]>([]);
  const [result, setResult] = useState<SetupOutcome | null>(null);

  const pwForm = useForm<SetupPassword>({ resolver: zodResolver(setupPasswordSchema), defaultValues: { password: "", confirm: "" } });
  const netForm = useForm<SetupNetwork>({ resolver: zodResolver(setupNetworkSchema), defaultValues: DEFAULT_NETWORK });

  const checks = useMutation({ mutationFn: setupApi.check, onError: (e) => toast.error(e.message) });
  const createNet = useMutation({
    mutationFn: setupApi.createNetwork,
    onSuccess: (n) => {
      setNetworkCreated(true);
      toast.success(`已创建 ${n.name}`);
    },
    onError: (e) => toast.error(e.message),
  });
  const containers = useQuery({ queryKey: ["setup", "containers"], queryFn: containersApi.list, enabled: step >= 6 });
  const createAdmin = useMutation({
    mutationFn: (password: string) => setupApi.completePanel(password, dbChoicePayload(database, db)),
    onSuccess: () => {
      setAdminReady(true);
      setStep((s) => s + 1);
    },
    onError: (e) => toast.error("创建管理员失败", { description: e.message }),
  });
  const complete = useMutation({
    mutationFn: () =>
      runSetup(
        {
          subscription: sourceTab === "sub" && sub.url.trim() ? { name: sub.name.trim() || "我的订阅", url: sub.url.trim() } : null,
          nodeLinks: sourceTab === "links" && links.trim() ? links : null,
          dns,
          containers: [...picked],
        },
        setProgress,
      ),
    onSuccess: setResult,
    onError: (e) => toast.error("初始化失败", { description: e.message }),
  });

  const key = STEPS[step].key;
  const { mutate: runChecks, data: checkData, isPending: checking, isIdle: checksIdle } = checks;
  useEffect(() => {
    if (key === "check" && checksIdle) runChecks();
  }, [key, checksIdle, runChecks]);

  const hasFail = checks.data?.some((c) => c.status === "fail") ?? true;
  const next = () => setStep((s) => Math.min(STEPS.length - 1, s + 1));
  const prev = () => setStep((s) => Math.max(0, s - 1));
  const candidates = (containers.data ?? []).filter((c) => c.state === "running" && !c.networks.some((n) => n.name === "host"));

  const submit = () => complete.mutate();

  if (result) {
    return (
      <Shell step={result.ok ? STEPS.length : step} rerun={rerun}>
        <StepHeader
          icon={result.ok ? PartyPopper : AlertTriangle}
          title={result.ok ? "初始化完成" : "初始化没有全部完成"}
          description={result.ok ? "DockFerry 已经开始工作" : "已完成的步骤会保留；按提示处理失败项后，可以在面板里继续配置或重新运行向导。"}
        />
        <StepList steps={result.steps} />
        <div className="mx-auto mb-8 grid max-w-sm grid-cols-2 gap-4 text-center">
          <div className="rounded-xl border p-5">
            <div className="text-3xl font-semibold tabular-nums">{result.containersJoined}</div>
            <div className="mt-1 text-xs text-muted-foreground">个容器加入代理</div>
          </div>
          <div className="rounded-xl border p-5">
            <div className="text-3xl font-semibold tabular-nums">{result.nodesAdded}</div>
            <div className="mt-1 text-xs text-muted-foreground">个节点已导入</div>
          </div>
        </div>
        <div className="flex justify-center">
          <Button
            size="lg"
            onClick={() => {
              router.replace("/");
              router.refresh();
            }}
          >
            进入仪表盘 <ArrowRight />
          </Button>
        </div>
      </Shell>
    );
  }

  return (
    <Shell step={step} rerun={rerun}>
      {key === "welcome" && (
        <>
          <StepHeader icon={LogoMark} title={rerun ? "重新运行初始化向导" : "欢迎使用 DockFerry"} description="用几分钟完成基础配置，之后都可以在面板里修改。" />
          <div className="flex justify-center">
            <Button size="lg" onClick={next}>
              开始 <ArrowRight />
            </Button>
          </div>
        </>
      )}

      {key === "password" &&
        (adminReady ? (
          <>
            <StepHeader icon={KeyRound} title="管理员已创建" description={rerun ? "修改密码请到「设置 → 安全」。" : "已登录，继续下一步配置网关。"} />
            <Footer onPrev={prev} onNext={next} />
          </>
        ) : (
          <form onSubmit={pwForm.handleSubmit((v) => !dbError && createAdmin.mutate(v.password))}>
            <StepHeader icon={KeyRound} title="设置管理员密码" description="用于登录面板，至少 8 位。点击下一步会立即创建管理员。" />
            <div className="mx-auto max-w-sm space-y-5">
              <Field label="密码" error={pwForm.formState.errors.password?.message}>
                <Input type="password" autoComplete="new-password" autoFocus {...pwForm.register("password")} />
              </Field>
              <Field label="确认密码" error={pwForm.formState.errors.confirm?.message}>
                <Input type="password" autoComplete="new-password" {...pwForm.register("confirm")} />
              </Field>
              <DatabasePicker status={database} value={db} onChange={setDb} />
            </div>
            <Footer onPrev={prev} nextType="submit" nextBusy={createAdmin.isPending} nextDisabled={!!dbError} hint={dbError ?? undefined} />
          </form>
        ))}

      {key === "check" && (
        <>
          <StepHeader icon={Stethoscope} title="环境检查" description="确认宿主机满足透明代理的条件。" />
          <div className="space-y-3">
            {checking && !checkData
              ? Array.from({ length: 6 }, (_, i) => <Skeleton key={i} className="h-16 rounded-xl" />)
              : checkData?.map((c) => (
                  <div key={c.id} className="rounded-xl border px-5 py-4">
                    <div className="flex items-start gap-3">
                      <CheckIcon status={c.status} />
                      <div className="min-w-0 flex-1">
                        <div className="font-medium">{c.name}</div>
                        <div className="mt-0.5 text-sm text-muted-foreground">{c.detail}</div>
                        {c.fix && (
                          <pre className="mt-3 overflow-x-auto rounded-lg bg-muted px-3 py-2 font-mono text-xs whitespace-pre-wrap">{c.fix}</pre>
                        )}
                      </div>
                    </div>
                  </div>
                ))}
          </div>
          <div className="mt-5 flex justify-center">
            <Button variant="ghost" onClick={() => runChecks()} disabled={checking}>
              {checking ? <Loader2 className="animate-spin" /> : <RefreshCw />} 重新检查
            </Button>
          </div>
          <Footer onPrev={prev} onNext={next} nextDisabled={checking || hasFail} hint={hasFail && !checking ? "请先修复失败项" : undefined} />
        </>
      )}

      {key === "network" && (
        <form
          onSubmit={netForm.handleSubmit((v) => {
            setNetwork(v);
            createNet.mutate(v);
          })}
        >
          <StepHeader icon={Network} title="创建代理网络" description="容器加入这个网络后，流量会经过 DockFerry。" />
          <div className="mx-auto max-w-md space-y-5">
            <Field label="网络名" error={netForm.formState.errors.name?.message}>
              <Input className="font-mono" {...netForm.register("name")} onChange={(e) => (netForm.setValue("name", e.target.value), setNetworkCreated(false))} />
            </Field>
            <div className="grid grid-cols-2 gap-4">
              <Field label="子网" error={netForm.formState.errors.subnet?.message}>
                <Input className="font-mono" {...netForm.register("subnet")} />
              </Field>
              <Field label="网关 IP" error={netForm.formState.errors.gateway?.message}>
                <Input className="font-mono" {...netForm.register("gateway")} />
              </Field>
            </div>
            <Button type="submit" variant={networkCreated ? "outline" : "default"} className="w-full" disabled={createNet.isPending}>
              {createNet.isPending ? <Loader2 className="animate-spin" /> : networkCreated ? <Check /> : <Network />}
              {networkCreated ? "已创建，点击可重新创建" : "一键创建"}
            </Button>
          </div>
          <Footer onPrev={prev} onNext={next} nextDisabled={!networkCreated} hint={!networkCreated ? "先创建网络" : undefined} />
        </form>
      )}

      {key === "source" && (
        <>
          <StepHeader icon={Rss} title="添加订阅或节点" description="也可以跳过，稍后在「节点」页添加。" />
          <Tabs value={sourceTab} onValueChange={(v) => setSourceTab(v as "sub" | "links")} className="mx-auto max-w-md">
            <TabsList className="mb-5 w-full">
              <TabsTrigger value="sub">订阅地址</TabsTrigger>
              <TabsTrigger value="links">分享链接</TabsTrigger>
            </TabsList>
            <TabsContent value="sub" className="space-y-5">
              <Field label="名称">
                <Input value={sub.name} onChange={(e) => setSub({ ...sub, name: e.target.value })} placeholder="我的订阅" />
              </Field>
              <Field label="订阅地址">
                <Input value={sub.url} onChange={(e) => setSub({ ...sub, url: e.target.value })} className="font-mono" placeholder="https://..." />
              </Field>
            </TabsContent>
            <TabsContent value="links">
              <Textarea rows={6} value={links} onChange={(e) => setLinks(e.target.value)} className="font-mono text-xs" placeholder={"vless://...\ntrojan://...\nhysteria2://..."} />
            </TabsContent>
          </Tabs>
          <Footer
            onPrev={prev}
            onSkip={() => (setSub({ name: "", url: "" }), setLinks(""), next())}
            onNext={next}
            nextDisabled={sourceTab === "sub" ? !sub.url.trim() : !links.trim()}
          />
        </>
      )}

      {key === "dns" && (
        <>
          <StepHeader icon={Globe} title="DNS 预设" description="选择上游组合，之后可以细调。" />
          <div className="mx-auto grid max-w-lg gap-4 sm:grid-cols-2">
            {(
              [
                { v: "domestic_first", title: "国内优先", desc: "默认阿里 DoH，国外域名走 Cloudflare" },
                { v: "foreign_first", title: "国外优先", desc: "默认 Cloudflare DoH，国内域名走阿里" },
              ] as const
            ).map((o) => (
              <button
                key={o.v}
                type="button"
                onClick={() => setDns({ ...dns, preset: o.v })}
                className={cn(
                  "rounded-xl border p-5 text-left transition-colors",
                  dns.preset === o.v ? "border-foreground ring-1 ring-foreground" : "hover:border-foreground/30",
                )}
              >
                <div className="flex items-center justify-between font-medium">
                  {o.title}
                  {dns.preset === o.v && <Check className="size-4" />}
                </div>
                <div className="mt-1.5 text-xs text-muted-foreground">{o.desc}</div>
              </button>
            ))}
          </div>
          <div className="mx-auto mt-6 max-w-lg divide-y rounded-xl border px-5">
            <SwitchRow title="广告过滤" className="py-4">
              <Switch checked={dns.adblock} onCheckedChange={(v) => setDns({ ...dns, adblock: v })} />
            </SwitchRow>
            <SwitchRow title="FakeIP" className="py-4">
              <Switch checked={dns.fakeip} onCheckedChange={(v) => setDns({ ...dns, fakeip: v })} />
            </SwitchRow>
          </div>
          <Footer onPrev={prev} onNext={next} />
        </>
      )}

      {key === "containers" && (
        <>
          <StepHeader icon={Boxes} title="选择走代理的容器" description="可以跳过，之后在「容器」页随时开关。" />
          <div className="max-h-[22rem] divide-y overflow-y-auto rounded-xl border">
            {containers.isPending
              ? Array.from({ length: 5 }, (_, i) => <Skeleton key={i} className="m-3 h-8" />)
              : candidates.map((c) => (
                  <label key={c.id} className="flex cursor-pointer items-center gap-3 px-5 py-3.5 hover:bg-muted/40">
                    <Checkbox
                      checked={picked.has(c.id) || c.proxied}
                      disabled={c.proxied}
                      onCheckedChange={(v) =>
                        setPicked((s) => {
                          const n = new Set(s);
                          if (v) n.add(c.id);
                          else n.delete(c.id);
                          return n;
                        })
                      }
                    />
                    <span className="min-w-0 flex-1 truncate font-medium">{c.name}</span>
                    {c.proxied ? <span className="text-xs text-muted-foreground">已在代理网络中</span> : <StatusBadge status={c.state} hideLabel />}
                  </label>
                ))}
          </div>
          <Footer onPrev={prev} onSkip={() => (setPicked(new Set()), next())} onNext={next} nextLabel={picked.size ? `选择了 ${picked.size} 个` : undefined} nextDisabled={picked.size === 0} />
        </>
      )}

      {key === "summary" && (
        <>
          <StepHeader icon={ClipboardCheck} title="确认并应用" description="检查一下，点击应用后立即生效。" />
          <dl className="divide-y rounded-xl border">
            {[
              ["代理网络", <Mono key="n">{`${network.name} · ${network.subnet}`}</Mono>],
              ["订阅 / 节点", sourceTab === "sub" && sub.url ? sub.name || "我的订阅" : sourceTab === "links" && links.trim() ? `${links.trim().split(/\s+/).length} 条分享链接` : "跳过"],
              ["DNS", `${dns.preset === "domestic_first" ? "国内优先" : "国外优先"} · 广告过滤${dns.adblock ? "开" : "关"} · FakeIP ${dns.fakeip ? "开" : "关"}`],
              ["走代理的容器", picked.size ? `${picked.size} 个` : "跳过"],
            ].map(([k, v]) => (
              <div key={String(k)} className="flex items-center justify-between gap-4 px-5 py-4">
                <dt className="text-muted-foreground">{k}</dt>
                <dd className="text-right">{v}</dd>
              </div>
            ))}
          </dl>
          {progress.length > 0 && <StepList steps={progress} className="mt-6" />}
          <Footer onPrev={complete.isPending ? undefined : prev} onNext={submit} nextLabel="应用" nextBusy={complete.isPending} />
        </>
      )}
    </Shell>
  );
}

const STEP_ICON = {
  running: <Loader2 className="size-5 shrink-0 animate-spin text-muted-foreground" />,
  ok: <CheckCircle2 className="size-5 shrink-0 text-success" />,
  warn: <AlertTriangle className="size-5 shrink-0 text-warning" />,
  error: <XCircle className="size-5 shrink-0 text-destructive" />,
  skipped: <ArrowRight className="size-5 shrink-0 text-muted-foreground" />,
} as const;

function StepList({ steps, className }: { steps: StepReport[]; className?: string }) {
  return (
    <ul className={cn("mx-auto mb-8 max-w-lg divide-y rounded-xl border", className)}>
      {steps.map((s) => (
        <li key={s.key} className="flex items-start gap-3 px-5 py-3.5">
          {STEP_ICON[s.status]}
          <div className="min-w-0 flex-1">
            <div className="font-medium">{s.label}</div>
            {s.detail && <div className="mt-0.5 text-sm break-words text-muted-foreground">{s.detail}</div>}
          </div>
        </li>
      ))}
    </ul>
  );
}

function Shell({ step, rerun, children }: { step: number; rerun: boolean; children: React.ReactNode }) {
  const pct = Math.round((Math.min(step, STEPS.length - 1) / (STEPS.length - 1)) * 100);
  const done = step >= STEPS.length;
  return (
    <div className="flex min-h-svh flex-col bg-background">
      <header className="flex h-16 items-center justify-between px-6 md:px-10">
        <Logo markClassName="size-6" />
        <span className="text-xs text-muted-foreground">{done ? "完成" : `第 ${step + 1} / ${STEPS.length} 步`}{rerun ? " · 重新运行" : ""}</span>
      </header>
      <div className="h-px bg-border">
        <div className="h-px bg-foreground transition-all duration-500" style={{ width: `${done ? 100 : pct}%` }} />
      </div>
      <nav aria-label="进度" className="mx-auto mt-6 hidden w-full max-w-3xl justify-between px-6 md:flex">
        {STEPS.map((s, i) => (
          <div key={s.key} className={cn("flex flex-col items-center gap-2 text-xs", i <= step ? "text-foreground" : "text-muted-foreground/60")}>
            <span className={cn("flex size-6 items-center justify-center rounded-full border text-[0.7rem]", i < step || done ? "border-foreground bg-foreground text-background" : i === step ? "border-foreground" : "")}>
              {i < step || done ? <Check className="size-3" /> : i + 1}
            </span>
            {s.label}
          </div>
        ))}
      </nav>
      <main className="mx-auto w-full max-w-2xl flex-1 px-6 py-12 md:py-16">{children}</main>
    </div>
  );
}

function Footer({
  onPrev,
  onNext,
  onSkip,
  skipLabel = "跳过",
  nextLabel = "下一步",
  nextDisabled,
  nextBusy,
  nextType = "button",
  hint,
}: {
  onPrev?: () => void;
  onNext?: () => void;
  onSkip?: () => void;
  skipLabel?: string;
  nextLabel?: string;
  nextDisabled?: boolean;
  nextBusy?: boolean;
  nextType?: "button" | "submit";
  hint?: string;
}) {
  return (
    <div className="mt-10 flex items-center gap-3 border-t pt-6">
      {onPrev && (
        <Button type="button" variant="ghost" onClick={onPrev}>
          <ArrowLeft /> 上一步
        </Button>
      )}
      <div className="ml-auto flex items-center gap-3">
        {hint && <span className="text-xs text-muted-foreground">{hint}</span>}
        {onSkip && (
          <Button type="button" variant="ghost" onClick={onSkip}>
            {skipLabel}
          </Button>
        )}
        <Button type={nextType} onClick={nextType === "button" ? onNext : undefined} disabled={nextDisabled || nextBusy}>
          {nextBusy && <Loader2 className="animate-spin" />}
          {nextLabel} {!nextBusy && <ArrowRight />}
        </Button>
      </div>
    </div>
  );
}
