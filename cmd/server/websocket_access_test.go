package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/gorilla/websocket"
	"github.com/meshcore-analyzer/users"
)

// feedFixture is a real server with the gate, the hub and main's two ways
// into the live feed.
type feedFixture struct {
	*authFixture
	hub   *Hub
	url   string
	clock atomic.Int64 // seconds the clock of the gate and the hub is ahead
	// beforeUpgrade runs between the gate and the upgrade on /ws.
	beforeUpgrade func()
}

func newFeedFixture(t *testing.T, mode accessMode, ping time.Duration) *feedFixture {
	t.Helper()
	f := &feedFixture{authFixture: newAccessFixture(t, mode), hub: NewHub()}
	f.hub.pingInterval = ping
	f.srv.hub = f.hub
	now := func() time.Time { return time.Now().Add(time.Duration(f.clock.Load()) * time.Second) }
	f.hub.now = now
	if a := f.srv.auth.access; a != nil {
		a.hub, a.now = f.hub, now
	}
	f.router = mux.NewRouter()
	f.router.Use(f.srv.accessGate)
	f.srv.registerAuthRoutes(f.router)
	f.router.HandleFunc("/api/nodes", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=300")
		io.WriteString(w, "12345")
	}).Methods("GET")
	f.router.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		if f.beforeUpgrade != nil {
			f.beforeUpgrade()
		}
		f.hub.ServeWS(w, r)
	})
	f.router.PathPrefix("/").Handler(wsOrStatic(f.hub, http.NotFoundHandler()))
	srv := httptest.NewServer(f.router)
	t.Cleanup(func() {
		f.hub.Close()
		srv.Close()
	})
	f.url = "ws" + strings.TrimPrefix(srv.URL, "http")
	return f
}

// dial returns the connection, or the refusal in a recorder.
func (f *feedFixture) dial(t *testing.T, path string, mods ...reqMod) (*websocket.Conn, *httptest.ResponseRecorder) {
	t.Helper()
	r := httptest.NewRequest("GET", "/", nil)
	for _, m := range mods {
		m(r)
	}
	conn, resp, err := websocket.DefaultDialer.Dial(f.url+path, r.Header)
	if err == nil {
		t.Cleanup(func() { conn.Close() })
		return conn, nil
	}
	if resp == nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
	return nil, w
}

// open dials and waits until the hub has the connection.
func (f *feedFixture) open(t *testing.T, path string, mods ...reqMod) *websocket.Conn {
	t.Helper()
	before := f.hub.ClientCount()
	conn, refused := f.dial(t, path, mods...)
	if conn == nil {
		t.Fatalf("%s = %d %s", path, refused.Code, refused.Body)
	}
	waitUntil(t, "registered", func() bool { return f.hub.ClientCount() > before })
	return conn
}

func expectRefused(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if w == nil {
		t.Fatalf("connected, want %d %s", status, code)
	}
	if b := decode[accessRefusal](t, w); w.Code != status || b.Code != code || b.Error == "" || !strings.HasPrefix(b.Docs, testBase+"/") {
		t.Fatalf("answer = %d %+v, want %d %s", w.Code, b, status, code)
	}
}

func expectClosed(t *testing.T, what string, conn *websocket.Conn) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			if !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
				t.Errorf("%s: %v, want a close frame", what, err)
			}
			return
		}
	}
}

// expectOpen checks that conn still gets what the hub broadcasts.
func (f *feedFixture) expectOpen(t *testing.T, what string, conn *websocket.Conn) {
	t.Helper()
	f.hub.Broadcast("mark")
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			t.Errorf("%s: %v", what, err)
			return
		}
		if string(msg) == `"mark"` {
			return
		}
	}
}

// expectHeartbeat waits for a ping tick: what was sent before now is read first.
func (f *feedFixture) expectHeartbeat(t *testing.T, what string, conn *websocket.Conn) {
	t.Helper()
	f.expectOpen(t, what, conn)
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for range 2 { // one of them may have been under way
		if _, _, err := conn.ReadMessage(); err != nil {
			t.Errorf("%s: %v", what, err)
			return
		}
	}
}

func (f *feedFixture) pass() reqMod {
	value, _ := f.srv.auth.access.passes.issue()
	return cookie(visitorCookieName, value)
}

var feedLimits = users.APIKeyLimits{PerDay: 100, PerMinute: 60, Burst: 60, LiveFeed: true}

func TestWSRefusedWithoutPass(t *testing.T) {
	f := newFeedFixture(t, accessEnforce, time.Minute)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	for _, p := range []string{"/ws", "/any/other/path"} {
		_, w := f.dial(t, p)
		expectRefused(t, w, 401, codeKeyRequired)
		f.open(t, p, f.pass())
		f.open(t, p, as(alice))
		f.open(t, p, header("X-API-Key", testAPIKey))
	}
}

func TestWSKeyNeedsLiveFeed(t *testing.T) {
	f := newFeedFixture(t, accessEnforce, time.Minute)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	without, _ := f.apiKey(t, alice.me.ID)
	_, w := f.dial(t, "/ws", bearer(without))
	expectRefused(t, w, 403, codeFeedNotAllowed)

	raw, _ := f.apiKeyWith(t, alice.me.ID, feedLimits)
	first := f.open(t, "/ws", bearer(raw))
	f.open(t, "/any/other/path", bearer(raw))
	_, w = f.dial(t, "/ws", bearer(raw))
	expectRefused(t, w, 429, codeRateLimit)
	if w.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}

	// A refused connection does not use up the day.
	f.flush(t)
	got := usageOf(t, f.st, "key")
	if len(got) != 2 || got[0].Requests+got[1].Requests != 2 || got[0].Refused != 1 || got[1].Refused != 1 {
		t.Errorf("usage = %+v", got)
	}

	first.Close()
	waitUntil(t, "a free connection", func() bool {
		conn, _ := f.dial(t, "/ws", bearer(raw))
		return conn != nil
	})
}

// A request that ends without a connection gives its place back.
func TestWSFailedUpgradeFreesTheKey(t *testing.T) {
	f := newFeedFixture(t, accessEnforce, time.Minute)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	raw, _ := f.apiKeyWith(t, alice.me.ID, feedLimits)
	for range 3 {
		// The upgrader answers 400: no Connection header.
		expectStatus(t, f.do("GET", "/ws", nil, header("Upgrade", "websocket"), bearer(raw)), 400)
	}
	f.open(t, "/ws", bearer(raw))
	f.open(t, "/ws", bearer(raw))
	if n := f.srv.auth.access.feeds; len(n) != 1 {
		t.Errorf("feeds = %v", n)
	}
}

func TestWSClosesOnRevokeAndDisable(t *testing.T) {
	f := newFeedFixture(t, accessEnforce, time.Minute)
	access := f.srv.auth.access
	admin := f.registerAndActivate(t, "admin@example.org", "Admin", pw)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	bob := f.registerAndActivate(t, "bob@example.org", "Bob", pw)
	bobKey, _ := f.apiKeyWith(t, bob.me.ID, feedLimits)
	others := map[string]*websocket.Conn{
		"visitor":   f.open(t, "/ws", f.pass()),
		"bob":       f.open(t, "/ws", as(bob)),
		"bob's key": f.open(t, "/ws", bearer(bobKey)),
	}
	aliceKey := func() (*websocket.Conn, *users.APIKey) {
		raw, k := f.apiKeyWith(t, alice.me.ID, feedLimits)
		return f.open(t, "/ws", bearer(raw)), k
	}
	must := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	conn, k := aliceKey()
	limits := feedLimits
	limits.PerDay++
	must(f.st.SetAPIKeyLimits(k.ID, limits, ""))
	f.reloadKeys(t)
	f.expectOpen(t, "new limits", conn)
	limits.LiveFeed = false
	must(f.st.SetAPIKeyLimits(k.ID, limits, ""))
	f.reloadKeys(t)
	expectClosed(t, "live feed off", conn)

	conn, k = aliceKey()
	_, _, err := f.st.IssueAPIKeyToken(alice.me.ID, k.ID)
	must(nil, err)
	f.reloadKeys(t)
	expectClosed(t, "new token", conn)

	conn, k = aliceKey()
	must(f.st.RevokeAPIKey(k.ID, admin.me.ID, ""))
	f.reloadKeys(t)
	expectClosed(t, "revoked", conn)

	conn = f.open(t, "/ws", as(alice))
	expectStatus(t, f.do("POST", "/api/auth/logout", nil, as(alice)), 200)
	expectClosed(t, "logout", conn)
	alice = f.login(t, "alice@example.org", pw)

	conn, _ = aliceKey()
	page := f.open(t, "/ws", as(alice))
	f.breakTable(t, "api_keys") // the reload fails, the keys go anyway
	expectStatus(t, f.do("POST", fmt.Sprintf("/api/admin/users/%d/disable", alice.me.ID), nil, as(admin)), 200)
	expectClosed(t, "key of the disabled account", conn)
	expectClosed(t, "disabled account", page)

	for what, c := range others {
		f.expectOpen(t, what, c)
	}
	if n := access.hub.CloseCallers(func(c accessCaller) bool { return c.kind == callerVisitor }); n != 1 {
		t.Errorf("CloseCallers = %d", n)
	}
	expectClosed(t, "visitor", others["visitor"])
}

// A key or session that ends after the gate checked it and before the hub has
// the socket.
func TestWSClosesWhenAccessEndsDuringUpgrade(t *testing.T) {
	f := newFeedFixture(t, accessEnforce, time.Minute)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	raw, k := f.apiKeyWith(t, alice.me.ID, feedLimits)
	f.beforeUpgrade = func() {
		if _, err := f.st.RevokeAPIKey(k.ID, alice.me.ID, ""); err != nil {
			t.Error(err)
		}
		if err := f.srv.auth.access.reloadKeys(); err != nil {
			t.Error(err)
		}
	}
	conn, _ := f.dial(t, "/ws", bearer(raw))
	if conn == nil {
		t.Fatal("not connected")
	}
	expectClosed(t, "key", conn)

	f.beforeUpgrade = func() { f.srv.auth.endCookieSession(alice.cookie.Value) }
	if conn, _ = f.dial(t, "/ws", as(alice)); conn == nil {
		t.Fatal("not connected")
	}
	expectClosed(t, "session", conn)
}

func TestWSClosesAtExpiry(t *testing.T) {
	f := newFeedFixture(t, accessEnforce, 10*time.Millisecond)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	raw, _ := f.apiKeyWith(t, alice.me.ID, feedLimits)
	visitor := f.open(t, "/ws", f.pass())
	page := f.open(t, "/ws", as(alice))
	key := f.open(t, "/ws", bearer(raw))
	f.expectOpen(t, "visitor", visitor)

	f.clock.Store(int64((visitorPassTTL + time.Minute) / time.Second))
	expectClosed(t, "visitor", visitor)
	f.expectOpen(t, "page", page)
	f.clock.Store(int64((f.srv.auth.set.sessionTTL + time.Hour) / time.Second))
	expectClosed(t, "page", page)
	f.expectOpen(t, "key", key)
}

func TestWSObserveAndOff(t *testing.T) {
	f := newFeedFixture(t, accessOff, time.Minute)
	f.expectOpen(t, "off", f.open(t, "/ws"))
	f.expectOpen(t, "off, unknown key", f.open(t, "/any/other/path", bearer("csk_unknown")))

	f = newFeedFixture(t, accessObserve, 10*time.Millisecond)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	without, _ := f.apiKey(t, alice.me.ID)
	raw, k := f.apiKeyWith(t, alice.me.ID, feedLimits)
	conns := map[string]*websocket.Conn{
		"nothing":               f.open(t, "/ws"),
		"key without live feed": f.open(t, "/ws", bearer(without)),
		"first":                 f.open(t, "/ws", bearer(raw)),
		"second":                f.open(t, "/ws", bearer(raw)),
		"third":                 f.open(t, "/ws", bearer(raw)),
		"visitor":               f.open(t, "/ws", f.pass()),
		"page":                  f.open(t, "/ws", as(alice)),
	}
	f.flush(t)
	got := usageOf(t, f.st, "key")
	if len(got) != 2 || got[0].Requests != 0 || got[0].Refused != 1 || got[1].Requests != 2 || got[1].Refused != 1 {
		t.Errorf("usage = %+v", got)
	}

	if _, err := f.st.RevokeAPIKey(k.ID, alice.me.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.srv.auth.access.accountChanged(alice.me.ID)
	f.clock.Store(int64((f.srv.auth.set.sessionTTL + time.Hour) / time.Second))
	for what, c := range conns {
		f.expectHeartbeat(t, what, c)
	}
}

// An Upgrade header on a data route does not make it a live feed request.
func TestUpgradeHeaderOnDataRoute(t *testing.T) {
	f := newFeedFixture(t, accessEnforce, time.Minute)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	raw, _ := f.apiKey(t, alice.me.ID) // no live feed
	w := f.do("GET", "/api/nodes", nil, header("Upgrade", "websocket"), bearer(raw))
	expectStatus(t, w, 200)
	if cc := w.Header().Get("Cache-Control"); cc != "private, max-age=300" {
		t.Errorf("Cache-Control = %q", cc)
	}
	f.flush(t)
	if got := usageOf(t, f.st, "key"); len(got) != 1 || got[0].Requests != 1 || got[0].Bytes != 5 || got[0].Refused != 0 {
		t.Errorf("usage = %+v", got)
	}
}
