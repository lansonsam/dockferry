package gateway

// DNS 注入：Docker 不支持运行时修改容器 DNS，只能按原配置重建容器替换。
// compose / Kubernetes / Swarm 等其他编排器管理的容器不自动替换：重建结果会被编排器覆盖，
// 或直接与编排器状态冲突，所以给出「改编排文件」的指引。
//
// 安全约束（对应 AGENTS.md 的假成功 / 数据安全红线）：
//   - 只操作被请求的那一个容器，且必须是 DockFerry 明确接管过的（策略里有 proxied 记录）并检查网络 ID；
//   - 按 inspect 原始配置重建：逐项保留 bind / named volume / 匿名卷 / tmpfs（匿名卷显式挂回原卷名，
//     绝不让 Docker 创建空匿名卷），可写层（未挂卷的运行时文件）无法迁移，提示文案不能承诺保留；
//   - 任何一步失败都在独立限时上下文里逐步补偿：先按 ID 核实操作是否生效，再改名 / 启动 / 删除，
//     复查最终状态；补偿失败如实报告未恢复的容器，不谎报「已恢复原状」；
//   - 重建完成后核对 DNS、网络、挂载和运行状态，核对不过回滚并保留旧容器；
//   - 注入前要求网关 DNS 服务真实就绪，重建后确认新容器网络与 DNS 配置无误才删除旧容器。

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"time"

	"dockferry.local/core/internal/platform/docker"
	"dockferry.local/core/internal/store"
)

const (
	injectBudget   = 90 * time.Second // 整个 InjectDNS 的预算：改名、停旧、创建、启动、核对、删除
	recoverTimeout = 20 * time.Second // 恢复 / 补偿与核对使用独立上下文，不受请求取消影响
)

// InjectDNS 按原配置重建容器并把 DNS 指到代理网络的网关（core DNS 前端监听它）。
// 返回新容器 ID。幂等：DNS 已经全部是目标值时直接报错提示，不重建。
func (s *Service) InjectDNS(ctx context.Context, id string) (string, error) {
	if err := s.Supported(); err != nil {
		return "", err
	}
	// 整个重建给一个总预算；恢复阶段的检查与补偿用独立上下文，不会被这个预算或请求取消打断。
	ctx, cancel := context.WithTimeout(ctx, injectBudget)
	defer cancel()

	s.networkMu.RLock()
	defer s.networkMu.RUnlock()
	d, unlock, err := s.resolveLocked(ctx, id)
	if err != nil {
		return "", err
	}
	defer unlock()
	cfg, err := s.networkConfig(ctx)
	if err != nil {
		return "", err
	}
	snap, err := s.inspectForInject(ctx, cfg, d.ID)
	if err != nil {
		return "", err
	}
	if snap.name != d.Name || snap.oldID != d.ID {
		return "", fail(ErrConflict, "容器身份变化，请刷新后重试")
	}
	var newID string
	defer func() {
		s.invalidateIPs()
		s.publish(map[string]any{"container": snap.name, "id": newID, "dnsInjected": snap.bound})
	}()
	// 写请求丢失响应时，守护进程可能在复查之后才完成，不能仅凭瞬时状态承诺已恢复。
	rollback := func(stage, msg string, cause error) (string, error) {
		detail := s.rollbackNewContainer(snap, newID)
		if detail != "" {
			msg += "；回滚未能完全恢复：" + detail
		} else if cause != nil || ctx.Err() != nil {
			msg += "；操作终态待确认，请复查 " + snap.name + " 和 " + snap.tmp
		} else {
			msg += "，已回滚并恢复旧容器"
		}
		return "", s.injectFail(stage, msg, cause)
	}
	if err := s.docker.Rename(ctx, d.ID, snap.tmp); err != nil {
		return rollback("rename", "旧容器改名失败", err)
	}
	if err := s.docker.Stop(ctx, d.ID); err != nil {
		return rollback("stop", "停止旧容器失败", err)
	}
	if clean, e := s.docker.WritableClean(ctx, d.ID); e != nil || !clean {
		return rollback("verify", "停止后无法确认可写层为空", e)
	}
	newID, err = s.docker.CreateRaw(ctx, snap.name, snap.body)
	if err != nil || newID == "" || newID == d.ID {
		return rollback("create", "创建新容器失败", errors.New("创建结果待确认"))
	}
	for _, running := range []bool{false, true} {
		if running {
			if err := s.docker.Start(ctx, newID); err != nil {
				return rollback("start", "启动新容器失败", err)
			}
		}
		chk, e := s.docker.RawInspect(ctx, newID)
		if e != nil || str(chk, "Id") != newID || str(chk, "Name") != "/"+snap.name || str(chk, "Config", "Labels", injectLabel) != snap.marker {
			return rollback("verify", "新容器身份核对失败", e)
		}
		if str(chk, "Image") != str(snap.body, "Image") {
			return rollback("verify", "镜像核对失败", nil)
		}
		if err := verifyMounts(snap.mounts, chk); err != nil {
			return rollback("verify", "新容器挂载核对失败", nil)
		}
		for _, key := range []string{"Binds", "Mounts", "Tmpfs", "ShmSize", "IpcMode"} {
			if !reflect.DeepEqual(obj(chk, "HostConfig")[key], obj(snap.body, "HostConfig")[key]) {
				return rollback("verify", "挂载选项核对失败", nil)
			}
		}
		if dns := strSlice(obj(chk, "HostConfig")["Dns"]); len(dns) != 1 || dns[0] != cfg.Gateway {
			return rollback("verify", "新容器 DNS 核对失败", nil)
		}
		if !running {
			if str(chk, "State", "Status") != "created" {
				return rollback("verify", "新容器状态异常", nil)
			}
			continue
		}
		if str(chk, "State", "Status") != "running" || !snap.verifyNetworks(obj(chk, "NetworkSettings", "Networks")) {
			return rollback("verify", "运行状态或网络地址核对失败", nil)
		}
	}
	if err := s.dnsReadyForInject(ctx, newID, snap.policy.NetworkID); err != nil {
		return rollback("verify", "目标网络 DNS 验证失败", err)
	}
	st, err := s.db()
	if err != nil {
		return rollback("verify", "无法保存接管记录", err)
	}
	pol := snap.policy
	pol.ContainerID = newID
	if _, err = st.SaveContainerPolicy(ctx, pol, "更新容器实例绑定"); err != nil {
		return rollback("verify", "接管记录更新失败，请核对绑定", err)
	}
	snap.bound = true
	old, e := s.docker.RawInspect(ctx, d.ID)
	if e != nil || str(old, "Id") != d.ID || str(old, "Name") != "/"+snap.tmp || str(old, "State", "Status") != "exited" {
		return newID, s.injectFail("remove-old", "新容器已接管，旧容器状态待确认，未删除", e)
	}
	if err := s.docker.RemoveContainer(ctx, d.ID, false); err != nil {
		return newID, s.injectFail("remove-old", fmt.Sprintf("新容器已接管（%s），旧容器清理待确认，请核实后再手动删除 %s", shortID(newID), snap.tmp), err)
	}
	return newID, nil
}

const injectLabel = "dockferry.rebuild.id"

func (snap *injectSnapshot) verifyNetworks(nets map[string]any) bool {
	if len(nets) != len(snap.endpoints) {
		return false
	}
	for name, raw := range snap.endpoints {
		want := raw.(map[string]any)
		got := obj(nets, name)
		if str(got, "NetworkID") != str(want, "NetworkID") || !reflect.DeepEqual(got["DriverOpts"], want["DriverOpts"]) {
			return false
		}
		for key, actual := range map[string]string{"IPv4Address": "IPAddress", "IPv6Address": "GlobalIPv6Address"} {
			// 动态地址允许重新分配，但原有的地址族不能丢失。
			if str(snap.previous, name, actual) != "" {
				addr, err := netip.ParseAddr(str(got, actual))
				if err != nil || addr.IsUnspecified() || addr.Is4() != (actual == "IPAddress") {
					return false
				}
			}
			ip := str(want, "IPAMConfig", key)
			if str(got, "IPAMConfig", key) != ip || ip != "" && str(got, actual) != ip {
				return false
			}
		}
	}
	return true
}

// injectSnapshot 是重建前核对通过、随后创建新容器所需的全部信息。
type injectSnapshot struct {
	marker     string
	bound      bool
	policy     store.ContainerPolicy
	oldID      string
	name       string
	tmp        string
	wasRunning bool
	body       map[string]any
	mounts     []mountSpec
	previous   map[string]any
	endpoints  map[string]any // 创建时保留的各网络身份和显式地址
}

// inspectForInject 在容器锁下核对容器是否允许重建并生成创建参数。
func (s *Service) inspectForInject(ctx context.Context, cfg NetworkConfig, id string) (*injectSnapshot, error) {
	n, err := s.docker.Network(ctx, cfg.Name)
	if errors.Is(err, docker.ErrNotFound) {
		return nil, fail(ErrConflict, "代理网络 %s 不存在，请先在网络页创建或修复", cfg.Name)
	}
	if err != nil {
		return nil, fail(ErrDocker, "读取代理网络失败（%s）：%s", "docker-network", s.dockerReason(err))
	}
	if !n.Managed() {
		return nil, fail(ErrConflict, "网络 %s 不是 DockFerry 创建的", cfg.Name)
	}
	raw, err := s.docker.RawInspect(ctx, id)
	if errors.Is(err, docker.ErrNotFound) {
		return nil, fail(ErrNotFound, "容器不存在")
	}
	if err != nil {
		return nil, fail(ErrDocker, "读取容器配置失败（%s）：%s", "docker-inspect", s.dockerReason(err))
	}
	name := strings.TrimPrefix(str(raw, "Name"), "/")
	hc := obj(raw, "HostConfig")
	cf := obj(raw, "Config")
	if cf == nil || hc == nil {
		return nil, fail(ErrInvalid, "容器 inspect 缺少 Config/HostConfig，无法安全重建")
	}
	labels := obj(cf, "Labels")
	if reason := orchestratorLabel(labels); reason != "" {
		return nil, fail(ErrInvalid, "容器由 %s 管理：重建出的新容器会被编排器覆盖或与编排器状态冲突，请在编排配置里声明 dns: [\"%s\"] 后由编排器重建", reason, cfg.Gateway)
	}
	mode := str(hc, "NetworkMode")
	if mode == "host" || mode == "none" || strings.HasPrefix(mode, "container:") {
		return nil, fail(ErrInvalid, "容器使用 %s 网络模式，不支持注入代理网络 DNS", mode)
	}
	if b, _ := hc["AutoRemove"].(bool); b {
		return nil, fail(ErrInvalid, "容器开了自动删除（--rm），停止即销毁，无法安全重建")
	}
	state := str(raw, "State", "Status")
	switch state {
	case "running", "exited", "created":
		// 已验证的稳定状态
	case "restarting":
		return nil, fail(ErrInvalid, "容器正在重启中，请稍后再试")
	case "paused":
		return nil, fail(ErrInvalid, "容器处于暂停（paused）状态，不支持重建注入，请先取消暂停")
	default:
		return nil, fail(ErrInvalid, "容器当前状态（%s）不是稳定状态，无法安全重建", state)
	}
	nets := obj(raw, "NetworkSettings", "Networks")
	if nets == nil || nets[cfg.Name] == nil {
		return nil, fail(ErrConflict, "容器尚未加入代理网络 %s，请先加入后再注入 DNS（否则 DNS 指向 %s 会不可达）", cfg.Name, cfg.Gateway)
	}
	// 网络 ID 必须与受管网络一致：同名网络被删除重建 / 配置改了网络名时，旧容器的网络身份已经变了。
	if got := str(nets, cfg.Name, "NetworkID"); got == "" || n.ID == "" || got != n.ID {
		return nil, fail(ErrConflict, "容器在 %s 网络里的网络 ID 与当前受管网络不一致，请先在网络页修复后再注入 DNS", cfg.Name)
	}
	// 必须是 DockFerry 明确接管过的容器（策略里有 proxied 记录），手动加入该网络的容器不能直接销毁重建。
	pol, err := s.policyForInject(ctx, name)
	if err != nil {
		return nil, err
	}
	if !pol.Proxied || pol.ContainerID == "" || pol.ContainerID != str(raw, "Id") || pol.NetworkID != n.ID {
		return nil, fail(ErrConflict, "容器 %s 没有 DockFerry 代理接管记录（可能是在面板外手动接入的网络），拒绝自动重建；请在面板「容器」页重新接入后再试", name)
	}
	if dns := strSlice(hc["Dns"]); len(dns) == 1 && dns[0] == cfg.Gateway {
		return nil, fail(ErrInvalid, "容器 DNS 已经是 %s，无需注入", cfg.Gateway)
	}
	if state != "running" {
		return nil, fail(ErrConflict, "停止的容器无法验证网络内解析，请先启动")
	}
	if len(networkDrift(cfg, n)) > 0 {
		return nil, fail(ErrConflict, "代理网络配置与实际网关不一致")
	}
	if clean, e := s.docker.WritableClean(ctx, id); e != nil || !clean {
		return nil, fail(ErrConflict, "无法确认可写层为空，请先备份并迁移数据，手动重建")
	}
	if err := s.dnsReadyForInject(ctx, id, n.ID); err != nil {
		return nil, err
	}

	mounts, err := parseMounts(raw)
	if err != nil {
		return nil, err
	}
	if err := rejectSpecialMounts(hc, raw); err != nil {
		return nil, err
	}

	// 组创建参数：Config 拍平 + HostConfig（只改 DNS）+ Mounts + NetworkingConfig。
	// 镜像用 digest 固定，避免 tag 漂移导致重建出来的是另一个版本。
	body := map[string]any{}
	for k, v := range cf {
		body[k] = v
	}
	if imageID := str(raw, "Image"); imageID != "" {
		body["Image"] = imageID
	}
	hostCopy := map[string]any{}
	for k, v := range hc {
		hostCopy[k] = v
	}
	hostCopy["Dns"] = []string{cfg.Gateway}
	delete(hostCopy, "AutoRemove") // 上面已拒绝，防御性再删一次
	body["HostConfig"] = hostCopy
	if err := mergeMounts(hostCopy, mounts, cf); err != nil {
		return nil, err
	}
	if str(raw, "Image") == "" {
		return nil, fail(ErrInvalid, "缺少镜像 ID")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, fail(ErrDocker, "无法生成重建标记")
	}
	marker := hex.EncodeToString(nonce[:])
	if labels == nil {
		labels = map[string]any{}
	}
	labels[injectLabel] = marker
	body["Labels"] = labels
	eps := map[string]any{}
	for netName := range nets {
		ep := obj(nets, netName)
		if str(ep, "NetworkID") == "" {
			return nil, fail(ErrConflict, "网络缺少不可变 ID")
		}
		cfgEp := map[string]any{}
		for _, key := range []string{"NetworkID", "DriverOpts", "GwPriority", "Aliases", "Links", "MacAddress"} {
			if v, ok := ep[key]; ok {
				cfgEp[key] = v
			}
		}
		ipam := obj(ep, "IPAMConfig")
		if ipam == nil {
			ipam = map[string]any{}
		}
		if netName == cfg.Name {
			ip := str(ep, "IPAddress")
			if ip == "" || pol.IP != "" && pol.IP != ip || str(ipam, "IPv4Address") != "" && str(ipam, "IPv4Address") != ip {
				return nil, fail(ErrConflict, "受管地址与策略不符")
			}
			ipam["IPv4Address"] = ip
		}
		if len(ipam) > 0 {
			cfgEp["IPAMConfig"] = ipam
		}
		eps[netName] = cfgEp
	}
	body["NetworkingConfig"] = map[string]any{"EndpointsConfig": eps}

	tmp := name + "-dfrebuild-" + marker[:10]
	return &injectSnapshot{
		marker: marker, policy: pol, oldID: str(raw, "Id"), name: name, tmp: tmp,
		wasRunning: state == "running",
		body:       body, mounts: mounts, endpoints: eps, previous: nets,
	}, nil
}

// policyForInject 校验容器有 DockFerry 的代理接管记录。
func (s *Service) policyForInject(ctx context.Context, name string) (store.ContainerPolicy, error) {
	st, err := s.db()
	if err != nil {
		return store.ContainerPolicy{}, err
	}
	pol, err := st.GetContainerPolicy(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		// 没有记录：下面按「未接管」拒绝。
		return store.ContainerPolicy{}, nil
	}
	if err != nil {
		return store.ContainerPolicy{}, fail(ErrDocker, "读取容器接管记录失败（%s）：%s", "docker-policy", "存储暂不可用")
	}
	return pol, nil
}

// dnsReadyForInject 在注入前确认网关 DNS 服务真实就绪：监听端口 > 0、网关 IP 可用、服务在运行。
func (s *Service) dnsReadyForInject(ctx context.Context, id, networkID string) error {
	cfg, err := s.networkConfig(ctx)
	if err != nil {
		return err
	}
	if s.opts.DNSPort <= 0 {
		return fail(ErrConflict, "网关 DNS 服务未启用（没有有效的监听端口），注入后容器将无法解析域名，已拒绝重建")
	}
	if gw, err := netip.ParseAddr(cfg.Gateway); err != nil || !gw.IsValid() {
		return fail(ErrConflict, "网关 IP %q 无效，无法作为容器 DNS，已拒绝重建", cfg.Gateway)
	}
	if s.opts.DNSReady == nil || s.opts.DNSProbe == nil {
		return fail(ErrConflict, "缺少 DNS 验证服务")
	}
	if ok, _ := s.opts.DNSReady(); !ok {
		return fail(ErrConflict, "DNS 前端未就绪")
	}
	n, e := s.docker.Network(ctx, cfg.Name)
	if e != nil || n.ID != networkID || len(networkDrift(cfg, n)) != 0 {
		return fail(ErrConflict, "网关网络状态异常")
	}
	if s.opts.DNSPort != 53 && !s.nf.DNSRedirectReady(ctx, s.spec(cfg)) {
		return fail(ErrConflict, "网关 DNS 重定向未就绪")
	}
	if s.opts.DNSProbe(ctx, cfg.Gateway, s.opts.DNSPort) != nil || s.docker.ProbeDNS(ctx, id, cfg.Gateway) != nil {
		return fail(ErrConflict, "网关 DNS 解析验证失败，请确认容器内有 nslookup 且网关可达")
	}
	return nil
}

// restoreOldContainer 在独立限时上下文里把旧容器恢复到原状（原名 + 原运行状态）。
// 每一步都先核实是否实际生效再决定是否继续，最后复查状态；补偿失败返回如实描述，不谎报恢复。
// 调用方必须已持有该容器的容器锁（rollbackNewContainer / 重建主流程持锁期间调用）。
func (s *Service) restoreOldContainer(rctx context.Context, snap *injectSnapshot) error {
	var problems []string
	// 先按 ID 核实容器还在，并看当前名字与状态（超时的改名 / 停止可能已经生效）。
	cur, err := s.docker.RawInspect(rctx, snap.oldID)
	if err != nil {
		return fmt.Errorf("旧容器 %s（%s）无法读取（%s），状态未知", snap.name, shortID(snap.oldID), s.dockerReason(err))
	}
	curName := strings.TrimPrefix(str(cur, "Name"), "/")
	curStatus := str(cur, "State", "Status")
	if str(cur, "Id") != snap.oldID || curName != snap.name && curName != snap.tmp {
		return errors.New("旧容器身份异常，待人工确认")
	}
	if curName != snap.name {
		// 名字被新容器占了时改名会失败，如实报告，不再重试。
		if err := s.docker.Rename(rctx, snap.oldID, snap.name); err != nil {
			// 再核实一次：超时也可能已改名成功。
			if again, e := s.docker.RawInspect(rctx, snap.oldID); e != nil || strings.TrimPrefix(str(again, "Name"), "/") != snap.name {
				var hint string
				if owner, oerr := s.containerNameOwner(rctx, snap.name); oerr == nil && owner != "" && owner != snap.oldID {
					hint = fmt.Sprintf("（名字被容器 %s 占用）", shortID(owner))
				}
				problems = append(problems, fmt.Sprintf("旧容器改名回 %s 失败%s（%s）", snap.name, hint, s.dockerReason(err)))
			}
		}
	}
	if snap.wasRunning && curStatus != "running" {
		if len(problems) > 0 {
			return fmt.Errorf("旧容器 %s 改名未恢复，保持停止", snap.name)
		}
		if err := s.docker.Start(rctx, snap.oldID); err != nil && !isAlreadyRunning(err) {
			problems = append(problems, fmt.Sprintf("旧容器重新启动失败（%s）", s.dockerReason(err)))
		}
	}
	// 复查最终状态：名字与运行状态都要回到原样。
	final, err := s.docker.RawInspect(rctx, snap.oldID)
	if err != nil {
		problems = append(problems, fmt.Sprintf("旧容器复查失败（%s）", s.dockerReason(err)))
	} else {
		if got := strings.TrimPrefix(str(final, "Name"), "/"); got != snap.name || str(final, "Id") != snap.oldID {
			problems = append(problems, "旧容器身份或名称未恢复")
		}
		if snap.wasRunning {
			if st := str(final, "State", "Status"); st != "running" {
				problems = append(problems, "旧容器尚未恢复运行")
			}
		}
	}
	if owner, e := s.docker.RawInspect(rctx, snap.name); e != nil || str(owner, "Id") != snap.oldID {
		problems = append(problems, "原名归属待确认")
	}
	if len(problems) > 0 {
		return fmt.Errorf("旧容器 %s（%s）未恢复：%s", snap.name, shortID(snap.oldID), strings.Join(problems, "；"))
	}
	return nil
}

// rollbackNewContainer 回滚新容器：先核实新容器是否还在 / 是否占着名字，再删除并恢复旧容器。
// 返回空串表示完全恢复；非空是未能恢复的详情。调用方持容器锁。
func (s *Service) rollbackNewContainer(snap *injectSnapshot, newID string) string {
	rctx, cancel := context.WithTimeout(context.Background(), recoverTimeout)
	defer cancel()
	if newID == "" || newID == snap.oldID {
		newID = snap.name
	}
	cur, err := s.docker.RawInspect(rctx, newID)
	if errors.Is(err, docker.ErrNotFound) && newID != snap.name {
		cur, err = s.docker.RawInspect(rctx, snap.name)
	}
	if err != nil && !errors.Is(err, docker.ErrNotFound) {
		return snap.name + " 状态未知，未恢复"
	}
	if err == nil && str(cur, "Id") != snap.oldID {
		id := str(cur, "Id")
		if id == "" || str(cur, "Config", "Labels", injectLabel) != snap.marker || str(cur, "Name") != "/"+snap.name {
			return snap.name + " 归属未知，未恢复"
		}
		_ = s.docker.RemoveContainer(rctx, id, true)
		if _, e := s.docker.RawInspect(rctx, id); !errors.Is(e, docker.ErrNotFound) {
			return snap.name + " 新容器清理待确认，旧容器未恢复"
		}
	}
	if err := s.restoreOldContainer(rctx, snap); err != nil {
		return err.Error()
	}
	return ""
}

// containerNameOwner 找出当前占用某个容器名的容器 ID（只用于在恢复失败时给出准确提示）。
func (s *Service) containerNameOwner(ctx context.Context, name string) (string, error) {
	list, err := s.docker.Containers(ctx)
	if err != nil {
		return "", err
	}
	for _, c := range list {
		if c.Name() == name {
			return c.ID, nil
		}
	}
	return "", nil
}

// —— 挂载迁移 ——

// mountSpec 是从 inspect 顶层 Mounts 还原的一条挂载。
type mountSpec struct {
	Type        string // bind / volume / tmpfs / ...
	Source      string // bind 的宿主机路径，或 volume 的来源（named volume）
	Name        string // volume 的卷名（named / anonymous 都有），其他为空
	Destination string
	Mode        string // rw / ro
	RW          bool
	Propagation string
}

func parseMounts(raw map[string]any) ([]mountSpec, error) {
	list, valid := raw["Mounts"].([]any)
	if raw["Mounts"] != nil && !valid {
		return nil, fail(ErrInvalid, "挂载格式无效")
	}
	out := make([]mountSpec, 0, len(list))
	for _, it := range list {
		m, ok := it.(map[string]any)
		if !ok {
			return nil, fail(ErrInvalid, "挂载格式无效")
		}
		mt := str(m, "Type")
		spec := mountSpec{
			Type: mt, Source: str(m, "Source"), Name: str(m, "Name"),
			Destination: str(m, "Destination"), Mode: str(m, "Mode"), RW: m["RW"] != false,
		}
		if spec.Destination == "" {
			return nil, fail(ErrInvalid, "容器挂载缺少目标路径，无法核对重建后的挂载，已拒绝自动重建")
		}
		spec.Propagation = str(m, "Propagation")
		if mt == "volume" && spec.Name == "" || mt == "bind" && spec.Source == "" {
			return nil, fail(ErrInvalid, "挂载来源不明，拒绝重建")
		}
		out = append(out, spec)
	}
	return out, nil
}

// Engine v1.48 只读取 HostConfig 内的挂载。按目标去重并原样保留现有选项。
func mergeMounts(hc map[string]any, mounts []mountSpec, cf map[string]any) error {
	invalid := func() error { return fail(ErrInvalid, "挂载来源不明、重复或选项冲突，拒绝重建") }
	byTarget := map[string]mountSpec{}
	for _, m := range mounts {
		if _, ok := byTarget[m.Destination]; ok {
			return invalid()
		}
		byTarget[m.Destination] = m
	}
	if len(strSlice(hc["VolumesFrom"])) != 0 {
		return invalid()
	}
	for _, key := range []string{"Binds", "Mounts", "VolumesFrom"} {
		if hc[key] != nil {
			if _, ok := hc[key].([]any); !ok {
				return invalid()
			}
		}
	}
	if hc["Tmpfs"] != nil && obj(hc, "Tmpfs") == nil {
		return invalid()
	}
	for dst := range obj(cf, "Volumes") {
		if _, ok := byTarget[dst]; !ok {
			return invalid()
		}
	}
	seen := map[string]bool{}
	for dst := range obj(hc, "Tmpfs") {
		if m, ok := byTarget[dst]; ok && m.Type != "tmpfs" {
			return invalid()
		}
		seen[dst] = true
	}
	binds := []any{}
	for _, bind := range strSlice(hc["Binds"]) {
		fields := strings.Split(bind, ":")
		if len(fields) > 3 {
			return invalid()
		}
		dst := fields[0]
		if len(fields) > 1 {
			dst = fields[1]
		}
		m, ok := byTarget[dst]
		if !ok || seen[dst] {
			return invalid()
		}
		if len(fields) == 1 && m.Type == "volume" {
			continue
		}
		if len(fields) < 2 || m.Type == "bind" && fields[0] != m.Source || m.Type == "volume" && fields[0] != m.Name || m.Type == "tmpfs" {
			return invalid()
		}
		seen[dst] = true
		binds = append(binds, bind)
	}
	if hc["Binds"] != nil {
		hc["Binds"] = binds
	}
	specs, _ := hc["Mounts"].([]any)
	for _, v := range specs {
		item, _ := v.(map[string]any)
		dst := str(item, "Target")
		m, ok := byTarget[dst]
		if !ok || seen[dst] || m.Type != str(item, "Type") || m.RW == (item["ReadOnly"] == true) {
			return invalid()
		}
		if m.Type == "volume" {
			if source := str(item, "Source"); source != "" && source != m.Name {
				return invalid()
			}
			item["Source"] = m.Name
		} else if m.Type == "bind" && str(item, "Source") != m.Source {
			return invalid()
		}
		seen[dst] = true
	}
	for _, m := range mounts {
		if seen[m.Destination] {
			continue
		}
		item := map[string]any{"Type": m.Type, "Target": m.Destination}
		if !m.RW {
			item["ReadOnly"] = true
		}
		switch m.Type {
		case "volume":
			item["Source"] = m.Name
		case "bind":
			item["Source"] = m.Source
			if m.Propagation != "" {
				item["BindOptions"] = map[string]any{"Propagation": m.Propagation}
			}
		case "tmpfs":
			if m.Mode != "" {
				return invalid()
			}
		default:
			return invalid()
		}
		specs = append(specs, item)
	}
	if len(specs) > 0 {
		hc["Mounts"] = specs
	}
	return nil
}

func verifyMounts(old []mountSpec, chk map[string]any) error {
	got, err := parseMounts(chk)
	if err != nil {
		return err
	}
	if len(got) != len(old) {
		return errors.New("挂载数量不符")
	}
	byDest := map[string]mountSpec{}
	for _, m := range got {
		byDest[m.Destination] = m
	}
	for _, want := range old {
		have, ok := byDest[want.Destination]
		if !ok || have.Type != want.Type || have.RW != want.RW || want.Type == "volume" && have.Name != want.Name || want.Type == "bind" && (have.Source != want.Source || have.Propagation != want.Propagation) {
			return errors.New("挂载来源或选项不符")
		}
	}
	return nil
}

func rejectSpecialMounts(hc, raw map[string]any) error {
	switch str(hc, "IpcMode") {
	case "", "private", "none":
	default:
		return fail(ErrInvalid, "不支持共享 IPC 命名空间")
	}
	list, _ := raw["Mounts"].([]any)
	for _, it := range list {
		m, _ := it.(map[string]any)
		switch str(m, "Type") {
		case "volume", "bind", "tmpfs":
		default:
			return fail(ErrInvalid, "不支持特殊挂载")
		}
		if str(m, "Destination") == "/dev/shm" {
			return fail(ErrInvalid, "不支持外部共享内存挂载")
		}
	}
	return nil
}

// orchestratorLabel 判断容器是否由其他编排器管理。
func orchestratorLabel(labels map[string]any) string {
	if labels == nil {
		return ""
	}
	has := func(k string) bool { return labels[k] != nil && fmt.Sprint(labels[k]) != "" }
	switch {
	case has("com.docker.compose.project"):
		return "compose"
	case has("com.docker.swarm.task.id"), has("com.docker.swarm.service.id"), has("com.docker.swarm.node.id"):
		return "Docker Swarm"
	case has("io.kubernetes.container.name"), has("io.kubernetes.pod.name"), has("io.kubernetes.pod.uid"):
		return "Kubernetes"
	}
	return ""
}

// 容器重建 / DNS 注入阶段的失败：用 ErrRebuild 归类（API 层映射 502 DOCKER_FAILED），
// 消息是已脱敏的中文说明，不拼接原始守护进程报错。
func (s *Service) injectFail(stage, msg string, cause error) error {
	switch stage {
	case "rename", "stop", "create", "start", "verify", "remove-old":
		return &Error{Kind: ErrRebuild, Msg: msg, Err: cause}
	}
	return &Error{Kind: ErrDocker, Msg: msg, Err: cause}
}

// isAlreadyRunning 判断 Docker 启动错误是否是已经运行（超时重试时常见）。
func isAlreadyRunning(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "already running")
}

// 只输出允许列表，不透传守护进程的路径、参数或凭据。
func (s *Service) dockerReason(err error) string {
	switch {
	case errors.Is(err, docker.ErrNotFound):
		return "目标不存在"
	case errors.Is(err, context.DeadlineExceeded):
		return "操作超时"
	case errors.Is(err, context.Canceled):
		return "请求取消"
	}
	return "Docker 操作失败"
}

func obj(m map[string]any, path ...string) map[string]any {
	cur := m
	for _, p := range path {
		if cur == nil {
			return nil
		}
		next, ok := cur[p].(map[string]any)
		if !ok {
			return nil
		}
		cur = next
	}
	return cur
}

func str(m map[string]any, path ...string) string {
	if len(path) == 0 || m == nil {
		return ""
	}
	if len(path) == 1 {
		s, _ := m[path[0]].(string)
		return s
	}
	return str(obj(m, path[:len(path)-1]...), path[len(path)-1])
}

func strSlice(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, it := range list {
		if s, ok := it.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
