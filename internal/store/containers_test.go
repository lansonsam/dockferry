package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestContainerPolicies(t *testing.T) { testContainerPolicies(t, openTestDB(t)) }

func testContainerPolicies(t *testing.T, db *DB) {
	{
		ctx := context.Background()
		if _, err := db.GetContainerPolicy(ctx, "web"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing err = %v", err)
		}
		// 加入网络、跟随规则：生成配置不变，不记草稿
		rev, err := db.SaveContainerPolicy(ctx, ContainerPolicy{Name: "web", Proxied: true, Outbound: "rule", IP: "172.30.0.10"}, "web 加入代理网络")
		if err != nil || rev != 0 {
			t.Fatalf("rev=%d err=%v", rev, err)
		}
		// 改为指定出站：记草稿
		rev, err = db.SaveContainerPolicy(ctx, ContainerPolicy{Name: "web", Proxied: true, Outbound: "香港", IP: "172.30.0.10"}, "web 出站改为香港")
		if err != nil || rev == 0 {
			t.Fatalf("rev=%d err=%v", rev, err)
		}
		p, err := db.GetContainerPolicy(ctx, "web")
		if err != nil || p.Outbound != "香港" || p.IP != "172.30.0.10" || !p.Proxied {
			t.Fatalf("policy %+v %v", p, err)
		}
		// 移出网络：路由规则消失，记草稿
		if rev, _ := db.SaveContainerPolicy(ctx, ContainerPolicy{Name: "web", Proxied: false, Outbound: "香港", IP: "172.30.0.10"}, "移出"); rev == 0 {
			t.Fatal("移出指定出站的容器应记草稿")
		}
		list, err := db.ListContainerPolicies(ctx)
		if err != nil || len(list) != 1 {
			t.Fatalf("list %v %v", list, err)
		}
		if err := db.PutSetting(ctx, "network", []byte(`{"name":"dockferry-net"}`)); err != nil {
			t.Fatal(err)
		}
		if err := db.PutSetting(ctx, "network", []byte(`{"name":"x"}`)); err != nil {
			t.Fatal(err)
		}
		if v, _ := db.GetSettings(ctx, "network"); !sameJSON(v, `{"name":"x"}`) {
			t.Fatalf("setting = %s", v)
		}
	}
}

// sameJSON 按语义比较 JSON：PostgreSQL 的 JSONB 会重新排版（`{"a": 1}`），不保留原始字节。
func sameJSON(a []byte, b string) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}
