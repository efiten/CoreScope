package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
)

// Through the real routes: /api/known-channels sets "public, max-age=30",
// after the middleware that sets no-store.
func TestGatedResponsesNotShared(t *testing.T) {
	const route, public, private = "/api/known-channels", "public, max-age=30", "private, max-age=30"
	sameOrigin := header("Sec-Fetch-Site", "same-origin")
	for _, mode := range []accessMode{accessOff, accessObserve, accessEnforce} {
		f := newAccessFixture(t, mode)
		alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
		f.router = mux.NewRouter()
		f.srv.RegisterRoutes(f.router)
		expect := func(what, want string, wantCookie bool, mods ...reqMod) {
			t.Helper()
			w := f.do("GET", route, nil, mods...)
			if got := w.Header().Get("Cache-Control"); w.Code != 200 || got != want {
				t.Errorf("%s: %s = %d %q, want %q", mode, what, w.Code, got, want)
			}
			if got := w.Header().Get("Set-Cookie") != ""; got != wantCookie {
				t.Errorf("%s: %s: cookie = %v", mode, what, got)
			}
		}
		now := time.Now()
		f.execDB(t, fmt.Sprintf(`UPDATE sessions SET last_seen_at = %d`, now.Add(-48*time.Hour).Unix()))
		if mode == accessOff {
			expect("account", public, false, as(alice))
			expect("anyone", public, false)
			continue
		}
		expect("extended session", "no-store", true, as(alice))
		expect("account", private, false, as(alice))
		expect("visitor", private, false, f.visitor())
		expect("operator", private, false, header("X-API-Key", testAPIKey))
		if mode == accessObserve {
			expect("renewed pass", "no-store", true, sameOrigin)
			expect("no access", private, false)
		}
		f.srv.auth.access.set.openPaths = map[string]bool{route: true}
		expect("open route", public, false, f.visitor())
	}
}

// Every way a handler can send its headers.
func TestGatedCacheControl(t *testing.T) {
	f := newAccessFixture(t, accessObserve)
	set := func(w http.ResponseWriter, cc string) { w.Header().Set("Cache-Control", cc) }
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		want    string
		code    int
	}{
		"304": {func(w http.ResponseWriter, _ *http.Request) {
			set(w, "public, max-age=300")
			w.WriteHeader(http.StatusNotModified)
		}, "private, max-age=300", 304},
		"write": {func(w http.ResponseWriter, _ *http.Request) {
			set(w, "max-age=300, Public")
			io.WriteString(w, "x")
		}, "max-age=300, private", 200},
		"copy": {func(w http.ResponseWriter, _ *http.Request) {
			set(w, "public")
			io.Copy(w, io.LimitReader(strings.NewReader("x"), 1))
		}, "private", 200},
		"flush": {func(w http.ResponseWriter, _ *http.Request) {
			set(w, "public")
			w.(http.Flusher).Flush()
		}, "private", 200},
		"nothing written": {func(w http.ResponseWriter, _ *http.Request) { set(w, "public") }, "private", 200},
		"no-store":        {func(w http.ResponseWriter, _ *http.Request) { set(w, "no-store") }, "no-store", 200},
		"no header":       {func(http.ResponseWriter, *http.Request) {}, "", 200},
	} {
		for _, renew := range []bool{false, true} {
			// A real server, because httptest's recorder does not freeze the
			// headers in every case.
			srv := httptest.NewServer(gzipMiddleware(f.srv.accessGate(tc.handler)))
			r, _ := http.NewRequest("GET", srv.URL+"/api/nodes", nil)
			want := tc.want
			if renew {
				r.Header.Set("Sec-Fetch-Site", "same-origin")
				want = "no-store"
			}
			resp, err := http.DefaultTransport.RoundTrip(r)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			srv.Close()
			if got := resp.Header.Get("Cache-Control"); got != want || resp.StatusCode != tc.code {
				t.Errorf("%s, renew %v: %d %q, want %d %q", name, renew, resp.StatusCode, got, tc.code, want)
			}
		}
	}
}

func TestGatedGzip(t *testing.T) {
	f := newAccessFixture(t, accessObserve)
	srv := httptest.NewServer(gzipMiddleware(f.srv.accessGate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=300")
		io.WriteString(w, `{"a":1}`)
	}))))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/nodes") // asks for gzip and unpacks it
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || !resp.Uncompressed || string(body) != `{"a":1}` || resp.Header.Get("Cache-Control") != "private, max-age=300" {
		t.Errorf("%v, gzip %v, %q, %v", err, resp.Uncompressed, body, resp.Header)
	}
}
