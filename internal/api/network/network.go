// Package network：代理网络 dockferry-net：查看、修改、修复、自动加入策略。只动项目自己的网络，不碰 Tailscale 的 ip rule 5210–5270 / 表 52。
//
// 阶段：M3。
// 依赖：Gateway（internal/gateway：Docker + nftables 编排）
// 事件：gateway 发布 container.changed
package network

import (
	"context"
	"errors"
	"net/http"

	"dockferry.local/core/internal/gateway"
	"dockferry.local/core/internal/httpx"
)

type Gateway interface {
	Network(ctx context.Context) (gateway.NetworkView, error)
	UpdateNetwork(ctx context.Context, in gateway.NetworkInput) (gateway.NetworkView, error)
	Repair(ctx context.Context) (gateway.NetworkView, error)
	AutoJoin(ctx context.Context) (gateway.AutoJoin, error)
	SetAutoJoin(ctx context.Context, a gateway.AutoJoin) (gateway.AutoJoin, error)
}

type Module struct{ gw Gateway }

func New(gw Gateway) *Module { return &Module{gw: gw} }

func (*Module) Name() string { return "network" }

func (m *Module) Mount(r *httpx.Router) {
	r.Handle("GET /api/v1/network", m.get)
	r.Handle("PUT /api/v1/network", m.update)
	r.Handle("POST /api/v1/network/repair", m.repair)
	r.Handle("GET /api/v1/network/auto-join", m.getAutoJoin)
	r.Handle("PUT /api/v1/network/auto-join", m.setAutoJoin)
}

func (m *Module) get(w http.ResponseWriter, r *http.Request) {
	v, err := m.gw.Network(r.Context())
	if WriteErr(w, err) {
		httpx.WriteJSON(w, http.StatusOK, v)
	}
}

func (m *Module) update(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Driver     *string `json:"driver"`
		Subnet     *string `json:"subnet"`
		Gateway    *string `json:"gateway"`
		GwPriority *int    `json:"gwPriority"`
		IPv6       *bool   `json:"ipv6"`
	}
	if !httpx.ReadJSON(w, r, &body) {
		return
	}
	if body.Driver == nil || body.Subnet == nil || body.Gateway == nil || body.GwPriority == nil || body.IPv6 == nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确：需要 driver、subnet、gateway、gwPriority、ipv6")
		return
	}
	v, err := m.gw.UpdateNetwork(r.Context(), gateway.NetworkInput{Driver: *body.Driver, Subnet: *body.Subnet, Gateway: *body.Gateway, GwPriority: *body.GwPriority, IPv6: *body.IPv6})
	if WriteErr(w, err) {
		httpx.WriteJSON(w, http.StatusOK, v)
	}
}

func (m *Module) repair(w http.ResponseWriter, r *http.Request) {
	v, err := m.gw.Repair(r.Context())
	if WriteErr(w, err) {
		httpx.WriteJSON(w, http.StatusOK, v)
	}
}

func (m *Module) getAutoJoin(w http.ResponseWriter, r *http.Request) {
	a, err := m.gw.AutoJoin(r.Context())
	if WriteErr(w, err) {
		httpx.WriteJSON(w, http.StatusOK, a)
	}
}

func (m *Module) setAutoJoin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled         *bool   `json:"enabled"`
		LabelSelector   *string `json:"labelSelector"`
		NameRegex       *string `json:"nameRegex"`
		DefaultOutbound *string `json:"defaultOutbound"`
		RestartOnJoin   *bool   `json:"restartOnJoin"`
	}
	if !httpx.ReadJSON(w, r, &body) {
		return
	}
	if body.Enabled == nil || body.LabelSelector == nil || body.NameRegex == nil || body.DefaultOutbound == nil || body.RestartOnJoin == nil {
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数不正确")
		return
	}
	a, err := m.gw.SetAutoJoin(r.Context(), gateway.AutoJoin{Enabled: *body.Enabled, LabelSelector: *body.LabelSelector, NameRegex: *body.NameRegex, DefaultOutbound: *body.DefaultOutbound, RestartOnJoin: *body.RestartOnJoin})
	if WriteErr(w, err) {
		httpx.WriteJSON(w, http.StatusOK, a)
	}
}

// WriteErr 把编排错误映射成 HTTP；没有错误时返回 true。
func WriteErr(w http.ResponseWriter, err error) bool {
	if err == nil {
		return true
	}
	var ge *gateway.Error
	msg := err.Error()
	if errors.As(err, &ge) {
		msg = ge.Msg
	}
	switch {
	case errors.Is(err, gateway.ErrUnsupported):
		httpx.WriteError(w, http.StatusServiceUnavailable, "GATEWAY_UNAVAILABLE", msg)
	case errors.Is(err, gateway.ErrInvalid):
		httpx.WriteError(w, http.StatusBadRequest, "VALIDATION_FAILED", msg)
	case errors.Is(err, gateway.ErrConflict):
		httpx.WriteError(w, http.StatusConflict, "CONFLICT", msg)
	case errors.Is(err, gateway.ErrNotFound):
		httpx.WriteError(w, http.StatusNotFound, "NOT_FOUND", msg)
	default:
		httpx.WriteError(w, http.StatusBadGateway, "DOCKER_FAILED", "Docker 操作失败："+msg)
	}
	return false
}
