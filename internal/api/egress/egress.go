// Package egress：出口 IP 检测 GET /egress-ip：分别经直连和当前代理出口查询公网 IP 与地区。
//
// 阶段：M2。直连查询不依赖内核，总能给出结果；代理出口经内核的 mixed 入站转发，
// 内核不在运行或查询失败时 proxy 为 null（合同 egressSchema 允许 null——
// 代理出口不可用是正常情况，不该让整个接口失败）。
// 依赖：platform/singbox（经指定出站发请求）
// 事件：无
package egress

import (
	"context"
	"errors"
	"net/http"

	"dockferry.local/core/internal/httpx"
)

// Kernel 是出口检测需要的内核能力（platform/singbox 实现）。
type Kernel interface {
	Running() bool
	// EgressIP 经直连（viaProxy=false）或代理出站查询出口 IP。
	EgressIP(ctx context.Context, viaProxy bool) (ip, country, countryCode string, err error)
}

type Module struct {
	kernel Kernel
}

func New(kernel Kernel) *Module { return &Module{kernel: kernel} }

func (*Module) Name() string { return "egress" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/egress-ip", m.get)
}

type egressInfo struct {
	IP          string `json:"ip"`
	Country     string `json:"country"`
	CountryCode string `json:"countryCode"`
}

// get 并行查询直连和代理出口。直连查询不依赖 sing-box（本机默认网络），内核未安装也能给出 direct。
// 两侧互不拖累：任一侧失败（国内直连 echo 服务常有抖动、内核没在运行）该侧为 null，
// 只有两侧都拿不到才报 502——不用假数据填空位，也不因一侧失败丢掉另一侧的真实结果。
func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	if m.kernel == nil {
		httpx.WriteError(w, http.StatusServiceUnavailable, "KERNEL_UNAVAILABLE", "内核组件未装配")
		return
	}
	type outcome struct {
		info egressInfo
		err  error
	}
	directCh := make(chan outcome, 1)
	proxyCh := make(chan outcome, 1)
	go func() {
		ip, country, code, err := m.kernel.EgressIP(r.Context(), false)
		directCh <- outcome{egressInfo{IP: ip, Country: country, CountryCode: code}, err}
	}()
	go func() {
		if !m.kernel.Running() {
			proxyCh <- outcome{err: errKernelNotRunning}
			return
		}
		ip, country, code, err := m.kernel.EgressIP(r.Context(), true)
		proxyCh <- outcome{egressInfo{IP: ip, Country: country, CountryCode: code}, err}
	}()
	direct, proxied := <-directCh, <-proxyCh
	directOK := direct.err == nil && direct.info.IP != ""
	proxyOK := proxied.err == nil && proxied.info.IP != ""
	if !directOK && !proxyOK {
		msg := "出口查询失败"
		if direct.err != nil {
			msg += "：" + direct.err.Error()
		}
		httpx.WriteError(w, http.StatusBadGateway, "EGRESS_FAILED", msg)
		return
	}
	out := map[string]any{"direct": nil, "proxy": nil}
	if directOK {
		out["direct"] = direct.info
	}
	if proxyOK {
		out["proxy"] = proxied.info
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

var errKernelNotRunning = errors.New("内核未在运行")
