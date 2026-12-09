package app

import (
	"testing"

	"dockferry.local/core/internal/store"
)

func TestOverviewSplitAndTop(t *testing.T) {
	rows := []store.TrafficRow{
		{Key: "direct", Up: 1, Down: 9}, {Key: "节点选择", Up: 5, Down: 95}, {Key: "block", Up: 7, Down: 7},
	}
	var d, p int64
	for _, r := range rows {
		s := splitOf(r)
		d, p = d+s.Direct, p+s.Proxy
	}
	if d != 10 || p != 100 {
		t.Fatalf("direct=%d proxy=%d（拦截不应计入）", d, p)
	}
	top := topBytes([]store.TrafficRow{{Key: "a", Down: 5}, {Key: "b", Down: 50}, {Key: "a", Up: 50}, {Key: "direct", Down: 999}},
		map[string]bool{"direct": true}, 1)
	if len(top) != 1 || top[0].Name != "a" || top[0].Bytes != 55 {
		t.Fatalf("top = %+v", top)
	}
}
