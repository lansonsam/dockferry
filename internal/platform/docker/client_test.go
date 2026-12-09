package docker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestClientCalls(t *testing.T) {
	var connectBody map[string]any
	var removed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/"+APIVersion+"/") {
			t.Errorf("缺少 API 版本前缀: %s", r.URL.Path)
		}
		p := strings.TrimPrefix(r.URL.Path, "/"+APIVersion)
		switch {
		case p == "/containers/json":
			if r.URL.Query().Get("all") != "1" {
				t.Error("应列出全部容器")
			}
			_, _ = io.WriteString(w, `[{"Id":"abc","Names":["/web"],"Image":"nginx","State":"running","Status":"Up","Labels":{"com.docker.compose.project":"demo"},
				"NetworkSettings":{"Networks":{"dockferry-net":{"IPAddress":"172.30.0.10","IPAMConfig":{"IPv4Address":"172.30.0.10"},"GwPriority":100}}}}]`)
		case p == "/networks/dockferry-net" && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"Id":"n1","Name":"dockferry-net","Driver":"bridge","Labels":{"dockferry.managed":"true"},
				"IPAM":{"Config":[{"Subnet":"172.30.0.0/24","Gateway":"172.30.0.1"}]},"Containers":{"abc":{"Name":"web","IPv4Address":"172.30.0.10/24"}}}`)
		case p == "/networks/other":
			_, _ = io.WriteString(w, `{"Id":"n2","Name":"other","Labels":{}}`)
		case p == "/networks/missing":
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"message":"network missing not found"}`)
		case p == "/networks/n1" && r.Method == http.MethodDelete:
			removed = true
		case p == "/networks/dockferry-net/connect":
			_ = json.NewDecoder(r.Body).Decode(&connectBody)
		default:
			t.Errorf("unexpected %s %s", r.Method, p)
		}
	}))
	defer srv.Close()
	c := NewHTTP(srv.URL)
	ctx := context.Background()

	list, err := c.Containers(ctx)
	if err != nil || len(list) != 1 || list[0].Name() != "web" || list[0].NetworkSettings.Networks["dockferry-net"].StaticIP() != "172.30.0.10" {
		t.Fatalf("containers %+v %v", list, err)
	}
	n, err := c.Network(ctx, "dockferry-net")
	if err != nil || !n.Managed() || n.IPAM.Config[0].Gateway != "172.30.0.1" {
		t.Fatalf("network %+v %v", n, err)
	}
	if _, err := c.Network(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing err = %v", err)
	}
	// 只删受管网络
	if err := c.RemoveNetwork(ctx, "other"); err == nil {
		t.Fatal("非受管网络不能删除")
	}
	if err := c.RemoveNetwork(ctx, "dockferry-net"); err != nil || !removed {
		t.Fatalf("remove %v %v", removed, err)
	}
	if err := c.Connect(ctx, "dockferry-net", "web", "172.30.0.11", 100); err != nil {
		t.Fatal(err)
	}
	ep := connectBody["EndpointConfig"].(map[string]any)
	if connectBody["Container"] != "web" || ep["GwPriority"] != float64(100) || ep["IPAMConfig"].(map[string]any)["IPv4Address"] != "172.30.0.11" {
		t.Fatalf("connect body %v", connectBody)
	}
}

func TestEvents(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Query().Get("filters"), `"start"`) {
			t.Error("filters 缺少 start")
		}
		_, _ = io.WriteString(w, `{"Action":"start","Actor":{"ID":"abc","Attributes":{"name":"web"}}}`+"\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got := make(chan Event, 1)
	go func() {
		_ = NewHTTP(srv.URL).Events(ctx, func(e Event) { got <- e })
	}()
	select {
	case e := <-got:
		if e.Action != "start" || e.Actor.Attributes["name"] != "web" {
			t.Fatalf("event %+v", e)
		}
	case <-ctx.Done():
		t.Fatal("没有收到事件")
	}
}
