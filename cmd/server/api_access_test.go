package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/meshcore-analyzer/users"
)

// testAccessSettings has the default limits.
func testAccessSettings(t testing.TB, mode accessMode) *apiAccessSettings {
	t.Helper()
	set, err := resolveAPIAccess(&APIAccessConfig{Mode: string(mode), NoticeDate: "2027-02-01", TermsFile: "terms.md"}, true,
		func(string) ([]byte, error) { return []byte("Terms"), nil })
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// newAccessFixture is the auth fixture behind the access gate, with one data
// route and a catch-all like main's.
func newAccessFixture(t *testing.T, mode accessMode) *authFixture {
	t.Helper()
	f := newAuthFixture(t, "admin@example.org")
	now := time.Now()
	if mode != accessOff {
		f.srv.auth.access = newAPIAccess(f.st, testAccessSettings(t, mode), testPasses(&now).key)
	}
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
	f.router = mux.NewRouter()
	f.router.Use(f.srv.accessGate)
	f.srv.registerAuthRoutes(f.router)
	f.router.HandleFunc("/api/nodes", ok).Methods("GET")
	f.router.HandleFunc("/ws", ok)
	f.router.PathPrefix("/").HandlerFunc(ok)
	return f
}

// apiKey returns an approved key of uid and its token.
func (f *authFixture) apiKey(t *testing.T, uid int64) (string, *users.APIKey) {
	t.Helper()
	return f.apiKeyWith(t, uid, users.APIKeyLimits{PerDay: 100, PerMinute: 10, Burst: 10})
}

func (f *authFixture) apiKeyWith(t *testing.T, uid int64, l users.APIKeyLimits) (string, *users.APIKey) {
	t.Helper()
	k, err := f.st.RequestAPIKey(uid, users.APIKeyRequest{Name: "Tool", Purpose: "Test", ExpectedPerDay: 10, TermsHash: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.st.ApproveAPIKey(k.ID, uid, l, ""); err != nil {
		t.Fatal(err)
	}
	raw, k, err := f.st.IssueAPIKeyToken(uid, k.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.reloadKeys(t)
	return raw, k
}

func (f *authFixture) reloadKeys(t *testing.T) {
	t.Helper()
	if a := f.srv.auth.access; a != nil {
		if err := a.reloadKeys(); err != nil {
			t.Fatal(err)
		}
	}
}

func cookie(name, value string) reqMod {
	return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: name, Value: value}) }
}

// refusalCode is the access code in the body, "" for any other answer.
func refusalCode(w *httptest.ResponseRecorder) string {
	m := regexp.MustCompile(`"code":"([a-z_]+)"`).FindStringSubmatch(w.Body.String())
	if m == nil {
		return ""
	}
	return m[1]
}

type accessRow struct {
	name string
	mods []reqMod
	code string // "" is served
}

func accessRows(t *testing.T, f *authFixture) []accessRow {
	t.Helper()
	now := time.Now()
	passes := testPasses(&now)
	pass, _ := passes.issue()
	now = now.Add(-25 * time.Hour)
	expired, _ := passes.issue()

	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	raw, _ := f.apiKey(t, alice.me.ID)
	revoked, k := f.apiKey(t, alice.me.ID)
	if _, err := f.st.RevokeAPIKey(k.ID, alice.me.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.reloadKeys(t)
	device := f.scopedToken(t, "alice@example.org", "Phone", deviceScopeRX, deviceScopeRepeaterClaim, deviceScopeRepeaterEdit)

	return []accessRow{
		{"nothing", nil, codeKeyRequired},
		{"nothing, same-origin browser", []reqMod{header("Sec-Fetch-Site", "same-origin")}, codePassRequired},
		{"nothing, cross-site browser", []reqMod{header("Sec-Fetch-Site", "cross-site")}, codeKeyRequired},
		{"valid pass", []reqMod{cookie(visitorCookieName, pass)}, ""},
		{"expired pass", []reqMod{cookie(visitorCookieName, expired)}, codeKeyRequired},
		{"expired pass, same-origin browser", []reqMod{cookie(visitorCookieName, expired), header("Sec-Fetch-Site", "same-origin")}, codePassRequired},
		{"valid session", []reqMod{as(alice)}, ""},
		{"unknown session", []reqMod{cookie(sessionCookieName, "nope")}, codeKeyRequired},
		{"unknown session plus a valid pass", []reqMod{cookie(sessionCookieName, "nope"), cookie(visitorCookieName, pass)}, ""},
		{"valid key", []reqMod{bearer(raw)}, ""},
		{"valid key, lower-case scheme", []reqMod{header("Authorization", "bearer "+raw)}, ""},
		{"valid key, trailing space", []reqMod{bearer(raw + " ")}, ""},
		{"key as a cookie", []reqMod{cookie(sessionCookieName, raw)}, codeKeyRequired},
		{"revoked key", []reqMod{bearer(revoked)}, codeKeyInvalid},
		{"revoked key plus a valid session", []reqMod{bearer(revoked), as(alice)}, codeKeyInvalid},
		{"revoked key plus a valid pass", []reqMod{bearer(revoked), cookie(visitorCookieName, pass)}, codeKeyInvalid},
		{"device token", []reqMod{bearer(device)}, codeKeyRequired},
		{"device token as a session", []reqMod{cookie(sessionCookieName, device)}, codeKeyRequired},
		{"basic auth plus a valid pass", []reqMod{header("Authorization", "Basic x"), cookie(visitorCookieName, pass)}, ""},
		{"unknown bearer plus a valid pass", []reqMod{bearer("abc"), cookie(visitorCookieName, pass)}, ""},
		{"operator key", []reqMod{header("X-API-Key", testAPIKey)}, ""},
		{"wrong operator key", []reqMod{header("X-API-Key", "wrong")}, codeKeyRequired},
	}
}

func TestClassify(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	for _, row := range accessRows(t, f) {
		w := f.do("GET", "/api/nodes", nil, row.mods...)
		want := http.StatusOK
		if row.code != "" {
			want = http.StatusUnauthorized
		}
		if w.Code != want || refusalCode(w) != row.code {
			t.Errorf("%s = %d %q, want %d %q", row.name, w.Code, refusalCode(w), want, row.code)
		}
	}
	w := f.do("GET", "/api/nodes", nil)
	body := decode[accessRefusal](t, w)
	if body.Error == "" || body.Code != codeKeyRequired || !strings.HasPrefix(body.Docs, testBase+"/") {
		t.Errorf("body = %+v", body)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	expectStatus(t, f.do("GET", "/api/no-such-route", nil), 401)
	expectStatus(t, f.do("OPTIONS", "/api/nodes", nil), 200)
	expectStatus(t, f.do("GET", "/nodes", nil), 200)
}

// The handler can read who called.
func TestClassifyCaller(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	raw, k := f.apiKey(t, alice.me.ID)
	var got accessCaller
	f.router = mux.NewRouter()
	f.router.Use(f.srv.accessGate)
	f.router.PathPrefix("/").HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = callerFrom(r.Context()) })
	call := func(mods ...reqMod) accessCaller {
		got = accessCaller{}
		f.do("GET", "/api/nodes", nil, mods...)
		return got
	}

	now := time.Now()
	pass, expires := testPasses(&now).issue()
	if c := call(cookie(visitorCookieName, pass)); c.kind != callerVisitor || c.address != "203.0.113.10" || !c.expires.Equal(expires) {
		t.Errorf("visitor = %+v", c)
	}
	for range 2 { // from users.db, then from the cache
		if c := call(as(alice)); c.kind != callerAccount || c.id != alice.me.ID || c.expires.Before(now.Add(29*24*time.Hour)) {
			t.Errorf("account = %+v", c)
		}
	}
	if c := call(bearer(raw)); c.kind != callerKey || c.id != k.ID || c.key == nil || c.key.PerDay != 100 {
		t.Errorf("key = %+v", c)
	}
	if c := call(header("X-API-Key", testAPIKey)); c.kind != callerOperator {
		t.Errorf("operator = %+v", c)
	}
}

func TestOperatorKeyMustBeStrong(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	f.srv.cfg.APIKey = ""
	expectStatus(t, f.do("GET", "/api/nodes", nil, header("X-API-Key", "")), 401)
	f.srv.cfg.APIKey = "short"
	expectStatus(t, f.do("GET", "/api/nodes", nil, header("X-API-Key", "short")), 401)
}

// wsOrStatic upgrades at any path, so an open path does not open the feed.
func TestAccessWebSocketAnyPath(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	f.srv.auth.access.set.openPaths = map[string]bool{"/api/extra": true}
	now := time.Now()
	pass, _ := testPasses(&now).issue()
	for _, p := range []string{"/ws", "/", "/any/path", "/api/healthz", "/api/account/none", "/api/admin/none", "/api/extra"} {
		for _, up := range []string{"websocket", "WebSocket", "h2c, websocket"} {
			w := f.do("GET", p, nil, header("Upgrade", up))
			if w.Code != 401 || refusalCode(w) != codeKeyRequired {
				t.Errorf("%s with Upgrade %q = %d", p, up, w.Code)
			}
		}
	}
	expectStatus(t, f.do("GET", "/ws", nil, header("Upgrade", "websocket"), cookie(visitorCookieName, pass)), 200)
	// Some HTTP clients offer h2c on every request.
	expectStatus(t, f.do("GET", "/api/extra", nil, header("Upgrade", "h2c")), 200)
}

func TestAccessOffChangesNothing(t *testing.T) {
	for _, mode := range []accessMode{accessOff, accessObserve} {
		f := newAccessFixture(t, mode)
		for _, row := range accessRows(t, f) {
			if w := f.do("GET", "/api/nodes", nil, row.mods...); w.Code != 200 {
				t.Errorf("%s: %s = %d", mode, row.name, w.Code)
			}
		}
	}
	noAccounts := &Server{cfg: &Config{}}
	w := httptest.NewRecorder()
	noAccounts.accessGate(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest("GET", "/api/nodes", nil))
	expectStatus(t, w, 404)
}

// accessOpenList is the "Always open" list of
// docs/specs/2026-12-30-api-access-design.md. Not in it: the device-token
// routes under /api/repeaters/ (TestDeviceTokenCatalog), preflights and
// apiAccess.openPaths.
var accessOpenList = []string{
	"/api/healthz", "/api/health", "/api/config/client", "/api/spec", "/api/docs", "/api/terms",
	"/api/auth/*", "/api/account", "/api/account/*", "/api/admin/*",
	"/api/mqtt-hook/*", "/api/mail/{provider}/webhook", "/api/notifications/unsubscribe",
	"/api/push-relay/enrollment-proof", "/api/visitor-pass",
}

func matchesOpenList(entry, tpl string) bool {
	if dir, ok := strings.CutSuffix(entry, "/*"); ok {
		return strings.HasPrefix(tpl, dir+"/")
	}
	ok, _ := path.Match(strings.Replace(entry, "{provider}", "*", 1), tpl)
	return ok
}

// A new route is refused without credentials until someone adds it to the
// open list on purpose.
func TestAccessRouteWalk(t *testing.T) {
	f := newLKFixture(t)
	now := time.Now()
	f.srv.auth.access = newAPIAccess(f.st, testAccessSettings(t, accessEnforce), testPasses(&now).key)
	f.router = mux.NewRouter()
	f.srv.RegisterRoutes(f.router)

	codes := []string{codeKeyRequired, codePassRequired, codeKeyInvalid}
	param := regexp.MustCompile(`\{[^}]+\}`)
	used := map[string]bool{}
	checked := 0
	err := f.router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		tpl, err := route.GetPathTemplate()
		if err != nil || strings.HasPrefix(tpl, "/__e2e/") {
			return nil // the preflight matcher; routes of the e2etest build
		}
		methods, err := route.GetMethods()
		if err != nil {
			methods = []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
		}
		open := false
		for _, e := range accessOpenList {
			if matchesOpenList(e, tpl) {
				open, used[e] = true, true
			}
		}
		for _, m := range methods {
			w := f.do(m, param.ReplaceAllString(tpl, "1"), nil)
			refused := w.Code == http.StatusUnauthorized && slices.Contains(codes, refusalCode(w))
			switch {
			case open && refused:
				t.Errorf("%s %s is in the open list but refused", m, tpl)
			case !open && !refused:
				t.Errorf("%s %s = %d without credentials, and it is not in the open list", m, tpl, w.Code)
			case !open:
				checked++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 50 {
		t.Errorf("only %d routes are checked: the fixture registers too little", checked)
	}

	var unregistered []string
	for _, e := range accessOpenList {
		if !used[e] {
			unregistered = append(unregistered, e)
		}
	}
	if len(unregistered) > 0 {
		t.Errorf("open list entries without a registered route = %v", unregistered)
	}
}

func TestOpenRouteIsExact(t *testing.T) {
	extra := map[string]bool{"/api/extra": true}
	for p, want := range map[string]bool{
		"/api/healthz": true, "/api/healthzz": false, "/api/healthz/": false,
		"/api/account": true, "/api/account/export": true, "/api/accounts": false,
		"/api/auth/me": true, "/api/authx": false, "/api/auth": false,
		"/api/admin/users": true, "/api/administrators": false,
		"/api/config/client": true, "/api/config/clientx": false, "/api/config/theme": false,
		"/api/mail/brevo/webhook": true, "/api/mail/a/b/webhook": false, "/api/mail//webhook": false, "/api/mail/webhook": false,
		"/api/mail/brevo/webhooks":  false,
		"/api/mqtt-hook/emqx/authn": true, "/api/mqtt-hooks": false,
		"/api/notifications/unsubscribe": true, "/api/notifications": false,
		"/api/terms": true, "/api/visitor-pass": true,
		"/api/extra": true, "/api/extra/more": false,
		"/api/repeaters/info": false, "/api/nodes": false, "/api/": false,
	} {
		r := httptest.NewRequest("GET", "http://x"+p, nil)
		if got := openRoute(r, extra); got != want {
			t.Errorf("openRoute(%s) = %v, want %v", p, got, want)
		}
	}
}

func TestDeviceTokenCatalog(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	get := func(tok string) *httptest.ResponseRecorder {
		return f.do("GET", "/api/repeaters/info", nil, bearer(tok))
	}
	for _, scope := range []string{deviceScopeRepeaterClaim, deviceScopeRepeaterEdit} {
		tok := f.scopedToken(t, "alice@example.org", "Phone", scope)
		expectStatus(t, get(tok), 200)
		expectStatus(t, f.do("GET", repPath(rpkA, "info"), nil, bearer(tok)), 200)
		expectStatus(t, f.do("GET", "/api/nodes", nil, bearer(tok)), 401)
	}
	for _, tok := range []string{f.scopedToken(t, "alice@example.org", "RX", deviceScopeRX), "unknown", ""} {
		w := get(tok)
		if w.Code != 401 || refusalCode(w) != codeKeyRequired {
			t.Errorf("catalog = %d %q", w.Code, refusalCode(w))
		}
	}
	expectStatus(t, f.do("GET", "/api/repeaters/info", nil, as(alice)), 200)
}

// Callers that authenticate with their own secret reach their handler.
func TestAccessMachineCallers(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	expectStatus(t, f.do("POST", "/api/mail/brevo/webhook", nil, bearer(testHook)), 200)
	w := f.do("POST", "/api/mail/brevo/webhook", nil, bearer("csk_not-an-api-key"))
	if w.Code != 401 || refusalCode(w) != "" {
		t.Errorf("wrong webhook secret = %d %s, want the handler's own 401", w.Code, w.Body)
	}
}

func TestKeyChangesApplyAtOnce(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	raw, k := f.apiKey(t, alice.me.ID)
	expectStatus(t, f.do("GET", "/api/nodes", nil, bearer(raw)), 200)
	if _, err := f.st.RevokeAPIKey(k.ID, alice.me.ID, ""); err != nil {
		t.Fatal(err)
	}
	f.reloadKeys(t)
	w := f.do("GET", "/api/nodes", nil, bearer(raw))
	if w.Code != 401 || refusalCode(w) != codeKeyInvalid {
		t.Fatalf("revoked key = %d %q", w.Code, refusalCode(w))
	}
}

// Every handler that ends sessions or an account takes effect on the next
// request, although sessions are cached.
func TestSessionCacheDropped(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	admin := f.registerAndActivate(t, "admin@example.org", "Admin", pw)
	user := func(name string) *client {
		return f.registerAndActivate(t, name+"@example.org", name, pw)
	}
	served := func(what string, c *client, want int) {
		t.Helper()
		if w := f.do("GET", "/api/nodes", nil, as(c)); w.Code != want {
			t.Errorf("%s = %d, want %d", what, w.Code, want)
		}
	}
	adminDo := func(method, path string) {
		t.Helper()
		expectStatus(t, f.do(method, path, nil, as(admin)), 200)
	}

	u := user("disabled")
	raw, _ := f.apiKey(t, u.me.ID)
	served("before disable", u, 200)
	base := fmt.Sprintf("/api/admin/users/%d", u.me.ID)
	adminDo("POST", base+"/disable")
	served("after disable", u, 401)
	expectStatus(t, f.do("GET", "/api/nodes", nil, bearer(raw)), 401)
	adminDo("POST", base+"/enable")
	expectStatus(t, f.do("GET", "/api/nodes", nil, bearer(raw)), 200)
	u = f.login(t, "disabled@example.org", pw)
	served("after enable and login", u, 200)
	adminDo("DELETE", base)
	served("after delete", u, 401)
	expectStatus(t, f.do("GET", "/api/nodes", nil, bearer(raw)), 401)

	u = user("selfdelete")
	raw, _ = f.apiKey(t, u.me.ID)
	served("before self-delete", u, 200)
	expectStatus(t, f.do("DELETE", "/api/account", passwordConfirmRequest{CurrentPassword: pw}, as(u)), 200)
	served("after self-delete", u, 401)
	expectStatus(t, f.do("GET", "/api/nodes", nil, bearer(raw)), 401)

	u = user("logout")
	served("before logout", u, 200)
	expectStatus(t, f.do("POST", "/api/auth/logout", nil, as(u)), 200)
	served("after logout", u, 401)

	u = user("devices")
	other := f.login(t, "devices@example.org", pw)
	served("other device", other, 200)
	sess, err := f.st.LookupSession(other.cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	expectStatus(t, f.do("DELETE", fmt.Sprintf("/api/account/sessions/%d", sess.ID), nil, as(u)), 200)
	served("ended device", other, 401)

	other = f.login(t, "devices@example.org", pw)
	served("other device", other, 200)
	expectStatus(t, f.do("POST", "/api/account/password",
		passwordChangeRequest{CurrentPassword: pw, NewPassword: pw + "2"}, as(u)), 200)
	served("other device after a password change", other, 401)
	served("this device after a password change", u, 200)

	expectStatus(t, f.do("POST", "/api/auth/forgot", emailRequest{Email: "devices@example.org"}, fromIP("198.51.100.7")), 200)
	expectStatus(t, f.do("POST", "/api/auth/reset", resetRequest{Token: f.lastToken(t), Password: pw}), 200)
	served("after a password reset", u, 401)
}

func TestSessionCache(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	c := sessionCache{now: func() time.Time { return now }}
	far := now.Add(24 * time.Hour)
	c.put("a", 1, far, c.generation())
	if id, exp, ok := c.get("a"); !ok || id != 1 || !exp.Equal(far) {
		t.Fatal("not cached")
	}
	now = now.Add(accessSessionTTL)
	if _, _, ok := c.get("a"); ok {
		t.Fatal("cached for longer than the TTL")
	}
	c.put("b", 1, now.Add(time.Second), c.generation())
	now = now.Add(time.Second)
	if _, _, ok := c.get("b"); ok {
		t.Fatal("cached past the session's expiry")
	}

	// A lookup that started before the account was dropped is not stored.
	gen := c.generation()
	c.drop(1)
	c.put("c", 1, far, gen)
	if _, _, ok := c.get("c"); ok {
		t.Fatal("stale lookup stored")
	}

	for i := range accessSessionMax + 1 {
		c.put(fmt.Sprint(i), int64(i), far, c.generation())
		if len(c.m) > accessSessionMax {
			t.Fatalf("%d entries", len(c.m))
		}
	}
	if _, _, ok := c.get(fmt.Sprint(accessSessionMax)); !ok {
		t.Fatal("newest entry missing")
	}
}

// callerOf classifies a GET of path without going through a handler.
func (f *authFixture) callerOf(path string, mods ...reqMod) (accessCaller, string) {
	r := httptest.NewRequest("GET", path, nil)
	r.RemoteAddr = "203.0.113.10:5555"
	for _, m := range mods {
		m(r)
	}
	return f.srv.classify(httptest.NewRecorder(), r)
}

// A failed reload must not leave the keys it was called for in use.
func TestKeysDroppedWhenReloadFails(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	admin := f.registerAndActivate(t, "admin@example.org", "Admin", pw)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	bob := f.registerAndActivate(t, "bob@example.org", "Bob", pw)
	aliceKey, _ := f.apiKey(t, alice.me.ID)
	bobKey, _ := f.apiKey(t, bob.me.ID)
	bobOther, other := f.apiKey(t, bob.me.ID)
	expect := func(what, raw string, want int) {
		t.Helper()
		if w := f.do("GET", "/api/nodes", nil, bearer(raw)); w.Code != want {
			t.Errorf("%s = %d, want %d", what, w.Code, want)
		}
	}
	expect("before", aliceKey, 200)

	f.breakTable(t, "api_keys") // the reload fails from here on
	expectStatus(t, f.do("POST", fmt.Sprintf("/api/admin/users/%d/disable", alice.me.ID), nil, as(admin)), 200)
	expect("key of the disabled account", aliceKey, 401)
	expect("key of another account", bobKey, 200)

	if err := f.srv.auth.access.reloadKeysWithout(func(k *accessKey) bool { return k.ID == other.ID }); err == nil {
		t.Fatal("reload did not fail")
	}
	expect("dropped by key id", bobOther, 401)
	expect("the account's other key", bobKey, 200)
}

// An API key is never looked up as a device token. The session row makes
// such a lookup visible: it would open the route.
func TestAPIKeyIsNoDeviceToken(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	device := f.scopedToken(t, "alice@example.org", "Phone", deviceScopeRepeaterClaim)
	const raw = "csk_unknown"
	f.execDB(t, fmt.Sprintf(`UPDATE sessions SET token_hash = '%s' WHERE token_hash = '%s'`, users.HashToken(raw), users.HashToken(device)))
	if c, code := f.callerOf("/api/repeaters/info", bearer(raw)); code != codeKeyInvalid {
		t.Errorf("caller = %+v, code %q", c, code)
	}
}

func TestUnknownSessionCached(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	now := time.Now()
	pass, _ := testPasses(&now).issue()
	leftover := []reqMod{cookie(sessionCookieName, "leftover"), cookie(visitorCookieName, pass)}
	kind := func(mods ...reqMod) callerKind {
		c, _ := f.callerOf("/api/nodes", mods...)
		return c.kind
	}
	if k := kind(leftover...); k != callerVisitor {
		t.Fatalf("kind = %v", k)
	}
	// A second lookup would find this session.
	hash := users.HashToken(alice.cookie.Value)
	f.execDB(t, fmt.Sprintf(`UPDATE sessions SET token_hash = '%s' WHERE token_hash = '%s'`, users.HashToken("leftover"), hash))
	if k := kind(leftover...); k != callerVisitor {
		t.Errorf("kind = %v: users.db was read again", k)
	}
	f.execDB(t, fmt.Sprintf(`UPDATE sessions SET token_hash = '%s'`, hash))

	// A new login works at once: it has a token of its own.
	c := f.login(t, "alice@example.org", pw)
	if k := kind(as(c)); k != callerAccount {
		t.Errorf("kind after login = %v", k)
	}

	// A database error is not an answer.
	c = f.login(t, "alice@example.org", pw)
	f.execDB(t, `ALTER TABLE sessions RENAME COLUMN csrf_token TO csrf_broken`)
	if k := kind(as(c)); k != callerNone {
		t.Errorf("kind on a database error = %v", k)
	}
	f.execDB(t, `ALTER TABLE sessions RENAME COLUMN csrf_broken TO csrf_token`)
	if k := kind(as(c)); k != callerAccount {
		t.Errorf("kind after a database error = %v", k)
	}
}

func TestExtendedSessionExpiry(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	now := time.Now()
	f.execDB(t, fmt.Sprintf(`UPDATE sessions SET last_seen_at = %d, expires_at = %d`,
		now.Add(-48*time.Hour).Unix(), now.Add(time.Hour).Unix()))
	for _, from := range []string{"users.db", "the cache"} {
		c, _ := f.callerOf("/api/nodes", as(alice))
		sess, err := f.st.LookupSession(alice.cookie.Value)
		if err != nil {
			t.Fatal(err)
		}
		if d := sess.ExpiresAt.Sub(c.expires); c.kind != callerAccount || d < -time.Second || d > time.Second {
			t.Errorf("from %s: expires = %v, stored %v", from, c.expires, sess.ExpiresAt)
		}
	}
}

func TestLogoutDropsCachedSessionWithoutLookup(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	expectStatus(t, f.do("GET", "/api/nodes", nil, as(alice)), 200)
	// Reading a session fails, deleting one still works.
	f.execDB(t, `ALTER TABLE sessions RENAME COLUMN csrf_token TO csrf_broken`)
	expectStatus(t, f.do("POST", "/api/auth/logout", nil, as(alice)), 200)
	expectStatus(t, f.do("GET", "/api/nodes", nil, as(alice)), 401)
}

// CORS through the real routes, with a catch-all like main's.
func TestAccessCORS(t *testing.T) {
	const origin = "https://app.example.net"
	const embedMethods, embedHeaders = "GET, HEAD, OPTIONS", "Content-Type, X-API-Key"
	for _, mode := range []accessMode{accessOff, accessObserve, accessEnforce} {
		f := newAccessFixture(t, mode)
		f.srv.cfg.CORSAllowedOrigins = []string{origin}
		f.router = mux.NewRouter()
		f.srv.RegisterRoutes(f.router)
		f.router.PathPrefix("/").HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })

		catalog := embedHeaders
		if mode != accessOff {
			catalog = "Authorization, " + embedHeaders
		}
		for p, want := range map[string]string{"/api/nodes": embedHeaders, "/api/repeaters/info": catalog} {
			w := f.do("OPTIONS", p, nil, header("Origin", origin), header("Access-Control-Request-Method", "GET"))
			h := w.Header()
			if w.Code != 204 || h.Get("Access-Control-Allow-Origin") != origin ||
				h.Get("Access-Control-Allow-Methods") != embedMethods || h.Get("Access-Control-Allow-Headers") != want {
				t.Errorf("%s: preflight of %s = %d %v", mode, p, w.Code, h)
			}
		}
		if mode == accessEnforce {
			w := f.do("GET", "/api/nodes", nil, header("Origin", origin))
			if w.Code != 401 || refusalCode(w) != codeKeyRequired || w.Header().Get("Access-Control-Allow-Origin") != origin {
				t.Errorf("refusal = %d %v", w.Code, w.Header())
			}
		}
	}
}
