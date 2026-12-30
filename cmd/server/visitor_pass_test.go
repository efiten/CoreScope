package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
)

func testPasses(now *time.Time) *visitorPasses {
	return &visitorPasses{key: []byte("0123456789abcdef0123456789abcdef"), now: func() time.Time { return *now }}
}

func TestVisitorPass(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	p := testPasses(&now)
	value, expires := p.issue()
	if !expires.Equal(now.Add(24 * time.Hour)) {
		t.Fatalf("expires = %v", expires)
	}
	if other, _ := p.issue(); other == value {
		t.Fatal("two passes are equal")
	}
	start := now
	for _, d := range []time.Duration{0, 24*time.Hour - time.Second} {
		now = start.Add(d)
		if got, ok := p.verify(value); !ok || !got.Equal(expires) {
			t.Fatalf("after %v: %v %v", d, got, ok)
		}
	}
	now = start.Add(24*time.Hour + time.Second)
	if _, ok := p.verify(value); ok {
		t.Fatal("expired pass verifies")
	}
	now = start

	// Every position, so the last character of each part is covered too.
	for i := range value {
		c := byte('A')
		if value[i] == c {
			c = 'B'
		}
		if _, ok := p.verify(value[:i] + string(c) + value[i+1:]); ok {
			t.Fatalf("pass with byte %d changed verifies", i)
		}
	}
	other := testPasses(&now)
	other.key = []byte("another key, also 32 bytes long!")
	if _, ok := other.verify(value); ok {
		t.Fatal("pass verifies under another key")
	}
	for _, v := range []string{"", ".", "a.b", value + "x", value[:len(value)-1], strings.Repeat("A", 10<<10)} {
		if _, ok := p.verify(v); ok {
			t.Fatalf("%.20q verifies", v)
		}
	}
}

func visitorCookie(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == visitorCookieName {
			return c
		}
	}
	return nil
}

func TestVisitorPassPages(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	passes := testPasses(&now)
	a, _ := newTestAuthService(t)
	a.access = &apiAccess{set: &apiAccessSettings{mode: accessObserve}, passes: passes}
	s := &Server{cfg: &Config{}, auth: a}
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	get := func(h http.Handler, method, path, accept, pass string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Accept", accept)
		if pass != "" {
			r.AddCookie(&http.Cookie{Name: visitorCookieName, Value: pass})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	h := s.visitorPassPages(next)
	const html = "text/html,application/xhtml+xml,*/*;q=0.8"

	w := get(h, "GET", "/", html, "")
	c := visitorCookie(w)
	if c == nil {
		t.Fatal("GET / set no pass")
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge != 24*60*60 {
		t.Errorf("cookie = %+v", c)
	}
	if _, ok := passes.verify(c.Value); !ok {
		t.Error("cookie does not verify")
	}
	a.set.secureCookie = false
	if plain := visitorCookie(get(h, "GET", "/", html, "")); plain == nil || plain.Secure {
		t.Errorf("cookie with secureCookie off = %+v", plain)
	}
	a.set.secureCookie = true
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("Cache-Control = %q", cc)
	}
	for _, path := range []string{"/area-map.html", "/nodes"} {
		if visitorCookie(get(h, "GET", path, html, "")) == nil {
			t.Errorf("GET %s set no pass", path)
		}
	}
	if visitorCookie(get(h, "GET", "/", html, "garbage")) == nil {
		t.Error("invalid pass not replaced")
	}

	start := now
	now = start.Add(12*time.Hour - time.Minute)
	if visitorCookie(get(h, "GET", "/", html, c.Value)) != nil {
		t.Error("pass younger than 12 hours replaced")
	}
	now = start.Add(12*time.Hour + time.Minute)
	if visitorCookie(get(h, "GET", "/", html, c.Value)) == nil {
		t.Error("older pass not replaced")
	}

	for _, req := range [][3]string{
		{"GET", "/app.js", html}, {"GET", "/api/nodes", html}, {"GET", "/", "application/json"},
		{"HEAD", "/", html}, {"POST", "/", html},
	} {
		if visitorCookie(get(h, req[0], req[1], req[2], "")) != nil {
			t.Errorf("%v set a pass", req)
		}
	}

	for name, off := range map[string]*Server{"no access": {cfg: &Config{}, auth: &authService{}}, "no accounts": {cfg: &Config{}}} {
		if w := get(off.visitorPassPages(next), "GET", "/", html, ""); visitorCookie(w) != nil || w.Header().Get("Cache-Control") != "" {
			t.Errorf("%s: headers = %v", name, w.Header())
		}
	}
}

func TestVisitorPassRoute(t *testing.T) {
	f := newAuthFixture(t)
	expectStatus(t, f.do("POST", "/api/visitor-pass", nil), 404) // mode off

	now := time.Now()
	f.srv.auth.access = newAPIAccess(f.st, &apiAccessSettings{mode: accessEnforce}, testPasses(&now).key)
	f.router = mux.NewRouter()
	f.srv.registerAuthRoutes(f.router)

	w := f.do("POST", "/api/visitor-pass", nil)
	expectStatus(t, w, 204)
	c := visitorCookie(w)
	if c == nil {
		t.Fatal("no pass cookie")
	}
	if _, ok := f.srv.auth.access.passes.verify(c.Value); !ok {
		t.Fatal("cookie does not verify")
	}
	expectStatus(t, f.do("POST", "/api/visitor-pass", nil, header("Origin", "https://evil.example.net")), 403)

	// The default fixture address is used up to the limit; a forged leftmost
	// X-Forwarded-For buys nothing.
	for i := 0; i < 29; i++ {
		expectStatus(t, f.do("POST", "/api/visitor-pass", nil), 204)
	}
	w = f.do("POST", "/api/visitor-pass", nil, header("X-Forwarded-For", "198.51.100.1"))
	expectStatus(t, w, 429)
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("429 without Retry-After")
	}
	expectStatus(t, f.do("POST", "/api/visitor-pass", nil, fromIP("198.51.100.7")), 204)

	// Behind a trusted proxy the rightmost entry counts.
	f.srv.auth.ipr = &wsLimiter{trustedProxies: parseCIDRList([]string{"10.0.0.0/8"}, "test")}
	proxied := func(xff string) *httptest.ResponseRecorder {
		return f.do("POST", "/api/visitor-pass", nil, fromIP("10.0.0.1"), header("X-Forwarded-For", xff))
	}
	for i := 0; i < 30; i++ {
		expectStatus(t, proxied(fmt.Sprintf("192.0.2.%d, 203.0.113.99", i)), 204)
	}
	expectStatus(t, proxied("192.0.2.200, 203.0.113.99"), 429)
	// A private peer that is no trusted proxy is not a distinct address, so it
	// is not limited.
	for i := 0; i < 31; i++ {
		expectStatus(t, f.do("POST", "/api/visitor-pass", nil, fromIP("192.168.1.5")), 204)
	}
}
