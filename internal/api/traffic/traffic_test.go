package traffic

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dockferry.local/core/internal/httpx"
	"dockferry.local/core/internal/store"
)

func TestWindows(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 3, 15, 13, 47, 0, 0, loc)
	cases := []struct {
		rng        string
		n          int
		first, end time.Time
	}{
		{"24h", 24, time.Date(2026, 3, 14, 14, 0, 0, 0, loc), time.Date(2026, 3, 15, 14, 0, 0, 0, loc)},
		{"7d", 28, time.Date(2026, 3, 8, 18, 0, 0, 0, loc), time.Date(2026, 3, 15, 18, 0, 0, 0, loc)},
		{"30d", 30, time.Date(2026, 2, 14, 0, 0, 0, 0, loc), time.Date(2026, 3, 16, 0, 0, 0, 0, loc)},
		{"12m", 12, time.Date(2025, 4, 1, 0, 0, 0, 0, loc), time.Date(2026, 4, 1, 0, 0, 0, 0, loc)},
	}
	for _, c := range cases {
		starts, end, ok := Windows(c.rng, now, loc)
		if !ok || len(starts) != c.n || !starts[0].Equal(c.first) || !end.Equal(c.end) {
			t.Fatalf("%s: n=%d first=%v end=%v ok=%v", c.rng, len(starts), starts[0], end, ok)
		}
	}
	if _, _, ok := Windows("1y", now, loc); ok {
		t.Fatal("非法 range 应失败")
	}
}

func TestBuild(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 3, 15, 13, 10, 0, 0, loc)
	starts, _, _ := Windows("24h", now, loc)
	// 无数据：buckets 为空数组，前端显示“暂无流量数据”。
	empty := Build("24h", "container", nil, starts)
	data, _ := json.Marshal(empty)
	if string(data) != `{"range":"24h","groupBy":"container","keys":[],"buckets":[],"totals":[]}` {
		t.Fatalf("empty = %s", data)
	}
	h := int64(3600_000)
	last := starts[23].UnixMilli()
	var rows []store.TrafficRow
	for i, k := range []string{"a", "b", "c", "d", "e", "f", "g", "t"} {
		rows = append(rows, store.TrafficRow{Bucket: last, Key: k, Up: 1, Down: int64(100 - i)})
	}
	rows = append(rows, store.TrafficRow{Bucket: last - h, Key: "a", Up: 5, Down: 50})
	out := Build("24h", "container", rows, starts)
	if len(out.Buckets) != 24 || len(out.Keys) != 6 || out.Keys[0] != "a" || out.Keys[5] != otherKey {
		t.Fatalf("keys = %v buckets = %d", out.Keys, len(out.Buckets))
	}
	if out.Buckets[23]["a"] != int64(100) || out.Buckets[22]["a"] != int64(50) || out.Buckets[0]["a"] != int64(0) {
		t.Fatalf("bucket a = %v / %v / %v", out.Buckets[23]["a"], out.Buckets[22]["a"], out.Buckets[0]["a"])
	}
	// 其他 = f(95) + g(94) + t_(93)；名为 t 的键不覆盖时间字段。
	if out.Buckets[23][otherKey] != int64(95+94+93) || out.Buckets[23]["t"] != starts[23].Format(time.RFC3339) {
		t.Fatalf("bucket[23] = %v", out.Buckets[23])
	}
	if out.Totals[0] != (total{Key: "a", Up: 6, Down: 150}) || out.Totals[5] != (total{Key: otherKey, Up: 3, Down: 282}) {
		t.Fatalf("totals = %v", out.Totals)
	}
}

type memHistory []store.TrafficRow

func (m memHistory) TrafficHistory(_ context.Context, dim string, from, to int64) ([]store.TrafficRow, error) {
	out := []store.TrafficRow{}
	for _, r := range m {
		if r.Dimension == dim && r.Bucket >= from && r.Bucket < to {
			out = append(out, r)
		}
	}
	return out, nil
}

func TestHistoryHandlerValidation(t *testing.T) {
	m := New(httpx.MustParseOrigins("http://localhost"), nil, memHistory{}, nil, nil)
	for _, q := range []string{"range=1y", "groupBy=rule", "range=24h&groupBy=nodes"} {
		rec := httptest.NewRecorder()
		m.history(rec, httptest.NewRequest(http.MethodGet, "/api/v1/traffic/history?"+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d", q, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	m.history(rec, httptest.NewRequest(http.MethodGet, "/api/v1/traffic/history", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("默认参数: %d %s", rec.Code, rec.Body)
	}
}
