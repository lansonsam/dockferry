package httpx

import (
	"net/http/httptest"
	"testing"
)

func TestProbeOptions(t *testing.T) {
	const target = "https://cp.cloudflare.com/generate_204"
	for _, tc := range []struct {
		query, wantTarget string
		wantTimeout       int
		valid             bool
	}{
		{"", "default", 4200, true},
		{"?target=" + target + "&timeoutMs=3000", target, 3000, true},
		{"?timeoutMs=0", "", 0, false},
		{"?target=" + target + "/other", "", 0, false},
	} {
		w := httptest.NewRecorder()
		got, ms, ok := ProbeOptions(w, httptest.NewRequest("POST", "/"+tc.query, nil), "default", 4200)
		if ok != tc.valid || got != tc.wantTarget || ms != tc.wantTimeout || (!ok && w.Code != 400) {
			t.Errorf("参数 %q 的测速选项不符合预期", tc.query)
		}
	}
}
