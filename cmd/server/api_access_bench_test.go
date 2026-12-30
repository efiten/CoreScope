package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/meshcore-analyzer/users"
)

// BenchmarkAccessGate has no users.db: a read of it would panic.
func BenchmarkAccessGate(b *testing.B) {
	const addresses, unlimited = 10_000, 1_000_000_000
	set := testAccessSettings(b, accessEnforce)
	set.visitor = accessLimits{perDay: unlimited, perMinute: unlimited, burst: unlimited}
	base, _ := url.Parse(testBase)
	access := newAPIAccess(nil, set, []byte("0123456789abcdef0123456789abcdef"))
	s := &Server{cfg: &Config{}, auth: &authService{set: &userMgmtSettings{baseURL: base}, ipr: &wsLimiter{}, access: access}}
	const raw = users.APIKeyTokenPrefix + "benchmark"
	access.keys.Store(&map[string]*accessKey{users.HashToken(raw): {
		APIKey: users.APIKey{ID: 1, APIKeyLimits: users.APIKeyLimits{PerDay: unlimited}},
		minute: newBurstLimiter(unlimited, unlimited)}})
	h := s.accessGate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))

	pass, _ := access.passes.issue()
	requests := func(mod reqMod) []*http.Request {
		list := make([]*http.Request, addresses)
		for i := range list {
			list[i] = httptest.NewRequest("GET", "/api/nodes", nil)
			list[i].RemoteAddr = fmt.Sprintf("198.18.%d.%d:5555", i/256, i%256)
			mod(list[i])
		}
		return list
	}
	visitors, keys := requests(cookie(visitorCookieName, pass)), requests(bearer(raw))
	for _, r := range visitors {
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	if n := len(access.visitorDay.used); n != addresses {
		b.Fatalf("%d known addresses", n)
	}
	for name, list := range map[string][]*http.Request{"visitor": visitors, "key": keys} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, list[i%addresses])
				if w.Code != 200 {
					b.Fatal(w.Code)
				}
			}
		})
	}
}
