package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"html"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/mux"
	"github.com/meshcore-analyzer/mailer"
	"github.com/meshcore-analyzer/users"
)

// testTermsHash is the hash of "Terms", the text of testAccessSettings.
var testTermsHash = fmt.Sprintf("%x", sha256.Sum256([]byte("Terms")))

func testAPIKeyRequest() apiKeyRequestBody {
	return apiKeyRequestBody{Name: "Weather site", URL: "https://weather.example.org", Purpose: "Shows nodes.\r\nOnce an hour.",
		ExpectedPerDay: 200, AcceptTerms: true, TermsHash: testTermsHash}
}

func testAPIKeyLimits() apiKeyLimitsBody {
	return apiKeyLimitsBody{PerDay: 5000, PerMinute: 60, Burst: 70, Note: "Name the source."}
}

// apiKeyPeople is the fixture behind the gate with an admin and a user.
func apiKeyPeople(t *testing.T) (f *authFixture, admin, pat *client) {
	t.Helper()
	f = newAccessFixture(t, accessEnforce)
	return f, f.registerAndActivate(t, "admin@example.org", "Admin", pw), f.registerAndActivate(t, "pat@example.org", "Pat", pw)
}

func accountKeyPath(id int64, suffix string) string {
	return fmt.Sprintf("/api/account/api-keys/%d%s", id, suffix)
}

func adminKeyPath(id int64, suffix string) string {
	return fmt.Sprintf("/api/admin/api-keys/%d%s", id, suffix)
}

func (f *authFixture) requestAPIKey(t *testing.T, c *client) apiKeyJSON {
	t.Helper()
	w := f.do("POST", "/api/account/api-keys", testAPIKeyRequest(), as(c))
	expectStatus(t, w, 201)
	return decode[apiKeyJSON](t, w)
}

func (f *authFixture) approveAPIKey(t *testing.T, admin *client, id int64, l apiKeyLimitsBody) adminAPIKeyJSON {
	t.Helper()
	w := f.do("POST", adminKeyPath(id, "/approve"), l, as(admin))
	expectStatus(t, w, 200)
	return decode[adminAPIKeyJSON](t, w)
}

func (f *authFixture) createAPIToken(t *testing.T, c *client, id int64) string {
	t.Helper()
	w := f.do("POST", accountKeyPath(id, "/token"), nil, as(c))
	expectStatus(t, w, 200)
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control of the token = %q", cc)
	}
	got := decode[apiKeyTokenJSON](t, w)
	if !strings.HasPrefix(got.Token, users.APIKeyTokenPrefix) || !got.Key.HasToken || !strings.HasPrefix(got.Token, got.Key.Prefix) || got.Key.ID != id {
		t.Fatalf("token answer has the key %+v", got.Key)
	}
	return got.Token
}

func (f *authFixture) useAPIKey(raw string) *httptest.ResponseRecorder {
	return f.do("GET", "/api/nodes", nil, bearer(raw))
}

func (f *authFixture) ownAPIKeys(t *testing.T, c *client) []accountAPIKeyJSON {
	t.Helper()
	w := f.do("GET", "/api/account/api-keys", nil, as(c))
	expectStatus(t, w, 200)
	return decode[accountAPIKeysJSON](t, w).Keys
}

func TestAPIKeyFlow(t *testing.T) {
	f, admin, pat := apiKeyPeople(t)
	k := f.requestAPIKey(t, pat)
	if k.Status != users.APIKeyPending || k.Name != "Weather site" || k.URL != "https://weather.example.org" ||
		k.Purpose != "Shows nodes.\nOnce an hour." || k.ExpectedPerDay != 200 || k.HasToken || k.Prefix != "" ||
		k.CreatedAt == "" || k.DecidedAt != nil {
		t.Fatalf("requested key = %+v", k)
	}
	expectStatus(t, f.do("POST", accountKeyPath(k.ID, "/token"), nil, as(pat)), 409)

	got := f.approveAPIKey(t, admin, k.ID, apiKeyLimitsBody{PerDay: 100, PerMinute: 1, Burst: 10, Note: "a\r\nb"})
	if got.Status != users.APIKeyApproved || got.PerDay != 100 || got.PerMinute != 1 || got.Burst != 10 || got.LiveFeed || got.Note != "a\nb" ||
		got.DecidedAt == nil || got.Owner == nil || got.Owner.Email != "pat@example.org" || got.Reviewer == nil || got.Reviewer.ID != admin.me.ID {
		t.Fatalf("approved key = %+v", got)
	}
	expectStatus(t, f.do("POST", adminKeyPath(k.ID, "/approve"), testAPIKeyLimits(), as(admin)), 409)

	first := f.createAPIToken(t, pat, k.ID)
	expectStatus(t, f.useAPIKey(first), 200)
	raw := f.createAPIToken(t, pat, k.ID)
	expectStatus(t, f.useAPIKey(first), 401)
	for i := range 9 {
		if w := f.useAPIKey(raw); w.Code != 200 {
			t.Fatalf("request %d of the burst = %d", i+2, w.Code)
		}
	}
	expectLimited(t, f.useAPIKey(raw), codeRateLimit)

	wider := apiKeyLimitsBody{PerDay: 100, PerMinute: 6000, Burst: 10, LiveFeed: true, Note: "wider"}
	w := f.do("PUT", adminKeyPath(k.ID, ""), wider, as(admin))
	expectStatus(t, w, 200)
	if got := decode[adminAPIKeyJSON](t, w); got.PerMinute != 6000 || !got.LiveFeed || got.Note != "wider" || !got.HasToken {
		t.Fatalf("changed key = %+v", got)
	}
	time.Sleep(20 * time.Millisecond) // 2 requests at 6000 a minute
	expectStatus(t, f.useAPIKey(raw), 200)

	f.flush(t)
	own := f.ownAPIKeys(t, pat)
	if len(own) != 1 || own[0].ID != k.ID || len(own[0].Usage) == 0 || own[0].Usage[0].Requests == 0 || own[0].Usage[0].Refused == 0 {
		t.Fatalf("own keys = %+v", own)
	}

	w = f.do("POST", adminKeyPath(k.ID, "/revoke"), decideRequest{Note: "over"}, as(admin))
	expectStatus(t, w, 200)
	if got := decode[adminAPIKeyJSON](t, w); got.Status != users.APIKeyRevoked || got.HasToken || got.Note != "over" {
		t.Fatalf("revoked key = %+v", got)
	}
	if w := f.useAPIKey(raw); w.Code != 401 || refusalCode(w) != codeKeyInvalid {
		t.Fatalf("a revoked key = %d %q", w.Code, refusalCode(w))
	}
}

func TestAPIKeyDelete(t *testing.T) {
	f, admin, pat := apiKeyPeople(t)
	k := f.requestAPIKey(t, pat)
	f.approveAPIKey(t, admin, k.ID, testAPIKeyLimits())
	raw := f.createAPIToken(t, pat, k.ID)
	expectStatus(t, f.useAPIKey(raw), 200)
	// Another user's key does not exist for the caller.
	expectStatus(t, f.do("DELETE", accountKeyPath(k.ID, ""), nil, as(admin)), 404)
	expectStatus(t, f.do("POST", accountKeyPath(k.ID, "/token"), nil, as(admin)), 404)
	expectStatus(t, f.do("DELETE", accountKeyPath(k.ID, ""), nil, as(pat)), 204)
	expectStatus(t, f.useAPIKey(raw), 401)
	if own := f.ownAPIKeys(t, pat); own == nil || len(own) != 0 {
		t.Fatalf("own keys after the delete = %+v; want an empty list", own)
	}
	expectStatus(t, f.do("DELETE", accountKeyPath(k.ID, ""), nil, as(pat)), 404)
	expectStatus(t, f.do("DELETE", "/api/account/api-keys/x", nil, as(pat)), 400)
}

// A change takes effect also when the keys cannot be read back: a trigger
// makes the row of another key unreadable together with the change.
func TestAPIKeyChangeWhenReloadFails(t *testing.T) {
	change := map[string]func(f *authFixture, admin, pat *client, id int64) *httptest.ResponseRecorder{
		"revoke": func(f *authFixture, admin, _ *client, id int64) *httptest.ResponseRecorder {
			return f.do("POST", adminKeyPath(id, "/revoke"), decideRequest{}, as(admin))
		},
		"limits": func(f *authFixture, admin, _ *client, id int64) *httptest.ResponseRecorder {
			return f.do("PUT", adminKeyPath(id, ""), testAPIKeyLimits(), as(admin))
		},
		"token": func(f *authFixture, _, pat *client, id int64) *httptest.ResponseRecorder {
			return f.do("POST", accountKeyPath(id, "/token"), nil, as(pat))
		},
		"delete": func(f *authFixture, _, pat *client, id int64) *httptest.ResponseRecorder {
			return f.do("DELETE", accountKeyPath(id, ""), nil, as(pat))
		},
	}
	for name, do := range change {
		t.Run(name, func(t *testing.T) {
			f, admin, pat := apiKeyPeople(t)
			other, k2 := f.apiKey(t, pat.me.ID)
			raw, k := f.apiKey(t, pat.me.ID)
			for _, event := range []string{"UPDATE", "DELETE"} {
				f.execDB(t, fmt.Sprintf(`CREATE TRIGGER spoil_%s AFTER %s ON api_keys WHEN OLD.id = %d BEGIN
					UPDATE api_keys SET created_at = 'x' WHERE id = %d; END`, event, event, k.ID, k2.ID))
			}
			if w := do(f, admin, pat, k.ID); w.Code >= 300 {
				t.Fatalf("change = %d %s", w.Code, w.Body)
			}
			expectStatus(t, f.useAPIKey(raw), 401)
			expectStatus(t, f.useAPIKey(other), 200)
		})
	}
}

func TestAPIKeyRequestRules(t *testing.T) {
	f, _, pat := apiKeyPeople(t)
	post := func(change func(*apiKeyRequestBody), mods ...reqMod) *httptest.ResponseRecorder {
		b := testAPIKeyRequest()
		if change != nil {
			change(&b)
		}
		return f.do("POST", "/api/account/api-keys", b, mods...)
	}
	device := f.scopedToken(t, "pat@example.org", "Phone", deviceScopeRX, deviceScopeRepeaterClaim, deviceScopeRepeaterEdit)
	cases := []struct {
		name   string
		change func(*apiKeyRequestBody)
		mods   []reqMod
		code   int
		msg    string
	}{
		{"logged out", nil, nil, 401, "not logged in"},
		{"no csrf", nil, []reqMod{as(&client{cookie: pat.cookie})}, 403, "CSRF check failed"},
		{"device token", nil, []reqMod{bearer(device)}, 403, "not allowed on this route"},
		{"terms", func(b *apiKeyRequestBody) { b.AcceptTerms = false }, []reqMod{as(pat)}, 400, "terms"},
		{"no terms hash", func(b *apiKeyRequestBody) { b.TermsHash = "" }, []reqMod{as(pat)}, 400, "termsHash"},
		{"other terms", func(b *apiKeyRequestBody) { b.TermsHash = "0" + b.TermsHash[1:] + "0" }, []reqMod{as(pat)}, 409, "read the terms again"},
		{"no name", func(b *apiKeyRequestBody) { b.Name = " " }, []reqMod{as(pat)}, 400, "name and purpose are required"},
		{"lone carriage return", func(b *apiKeyRequestBody) { b.Purpose = "a\rb" }, []reqMod{as(pat)}, 400, "control characters"},
		{"url", func(b *apiKeyRequestBody) { b.URL = "javascript:alert(1)" }, []reqMod{as(pat)}, 400, "URL must start with"},
		{"expected", func(b *apiKeyRequestBody) { b.ExpectedPerDay = 0 }, []reqMod{as(pat)}, 400, "expected requests per day"},
	}
	// More refusals than requests a day: a refused request does not count.
	for _, c := range cases {
		if w := post(c.change, c.mods...); w.Code != c.code || !strings.Contains(w.Body.String(), c.msg) {
			t.Errorf("%s: %d %s; want %d containing %q", c.name, w.Code, w.Body, c.code, c.msg)
		}
	}
	w := f.do("POST", "/api/account/api-keys", map[string]any{"name": "a", "purpose": "b", "expectedPerDay": 1.5, "acceptTerms": true, "termsHash": testTermsHash}, as(pat))
	expectStatus(t, w, 400)

	if keys, err := f.st.APIKeysByUser(pat.me.ID); err != nil || len(keys) != 0 {
		t.Fatalf("refused requests stored %+v, %v", keys, err)
	}
	old := testAPIKeyRequest()
	old.TermsHash = "old"
	if e := decode[codedError](t, f.do("POST", "/api/account/api-keys", old, as(pat))); e.Code != "terms_changed" || e.Error == "" {
		t.Errorf("changed terms = %+v", e)
	}

	var last apiKeyJSON
	for range 3 {
		last = f.requestAPIKey(t, pat)
	}
	if w := post(nil, as(pat)); w.Code != 409 || !strings.Contains(w.Body.String(), "open requests") {
		t.Fatalf("4th pending = %d %s", w.Code, w.Body)
	}
	keys, err := f.st.APIKeysByUser(pat.me.ID)
	if err != nil || len(keys) != 3 || keys[0].TermsHash != f.srv.auth.access.set.termsHash {
		t.Fatalf("stored keys = %+v, %v", keys, err)
	}

	// Deleting makes room again, up to the request limit.
	for range maxAPIKeyRequests - 3 {
		expectStatus(t, f.do("DELETE", accountKeyPath(last.ID, ""), nil, as(pat)), 204)
		last = f.requestAPIKey(t, pat)
	}
	expectStatus(t, f.do("DELETE", accountKeyPath(last.ID, ""), nil, as(pat)), 204)
	if w := post(nil, as(pat)); w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("over the request limit = %d %s", w.Code, w.Body)
	}
	sam := f.registerAndActivate(t, "sam@example.org", "Sam", pw)
	f.requestAPIKey(t, sam)
}

// The refill the OpenAPI text describes: one more request every 4.8 hours.
func TestAPIKeyRequestRefill(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	now := f.fakeClock()
	l := f.srv.auth.access.keyRequests
	for i := range 5 {
		if ok, _ := l.take("user:1"); !ok {
			t.Fatalf("request %d refused", i+1)
		}
	}
	if ok, wait := l.take("user:1"); ok || wait.Round(time.Second) != 288*time.Minute {
		t.Fatalf("6th request = %v, wait %v", ok, wait)
	}
	*now = now.Add(289 * time.Minute)
	if ok, _ := l.take("user:1"); !ok {
		t.Error("refused after the wait")
	}
	if ok, _ := l.take("user:1"); ok {
		t.Error("two requests came back at once")
	}
}

func TestAPIKeyDecisionRules(t *testing.T) {
	f, admin, pat := apiKeyPeople(t)
	k := f.requestAPIKey(t, pat)
	bad := testAPIKeyLimits()
	bad.Burst = 0
	expectStatus(t, f.do("POST", adminKeyPath(k.ID, "/approve"), bad, as(admin)), 400)
	expectStatus(t, f.do("PUT", adminKeyPath(k.ID, ""), testAPIKeyLimits(), as(admin)), 409)
	expectStatus(t, f.do("POST", adminKeyPath(k.ID, "/revoke"), decideRequest{}, as(admin)), 409)
	expectStatus(t, f.do("POST", adminKeyPath(k.ID, "/reject"), decideRequest{Note: strings.Repeat("a", 501)}, as(admin)), 400)
	expectStatus(t, f.do("POST", adminKeyPath(k.ID+99, "/reject"), decideRequest{}, as(admin)), 404)
	expectStatus(t, f.do("POST", "/api/admin/api-keys/0/reject", decideRequest{}, as(admin)), 400)
	w := f.do("POST", adminKeyPath(k.ID, "/reject"), decideRequest{Note: "no\r\nthanks"}, as(admin))
	expectStatus(t, w, 200)
	if got := decode[adminAPIKeyJSON](t, w); got.Status != users.APIKeyRejected || got.Note != "no\nthanks" {
		t.Fatalf("rejected key = %+v", got)
	}

	for range 5 {
		f.apiKey(t, pat.me.ID)
	}
	k = f.requestAPIKey(t, pat)
	if w := f.do("POST", adminKeyPath(k.ID, "/approve"), testAPIKeyLimits(), as(admin)); w.Code != 409 || !strings.Contains(w.Body.String(), "active") {
		t.Fatalf("6th active key = %d %s", w.Code, w.Body)
	}
}

func TestAPIKeyAdminOnly(t *testing.T) {
	f, _, pat := apiKeyPeople(t)
	k := f.requestAPIKey(t, pat)
	raw, _ := f.apiKey(t, pat.me.ID)
	for _, rt := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/admin/api-access", nil},
		{"POST", adminKeyPath(k.ID, "/approve"), testAPIKeyLimits()},
		{"PUT", adminKeyPath(k.ID, ""), testAPIKeyLimits()},
		{"POST", adminKeyPath(k.ID, "/reject"), decideRequest{}},
		{"POST", adminKeyPath(k.ID, "/revoke"), decideRequest{}},
	} {
		if w := f.do(rt.method, rt.path, rt.body, as(pat)); w.Code != 403 {
			t.Errorf("%s %s as a user = %d, want 403", rt.method, rt.path, w.Code)
		}
		if w := f.do(rt.method, rt.path, rt.body, bearer(raw)); w.Code != 403 {
			t.Errorf("%s %s with an API key = %d, want 403", rt.method, rt.path, w.Code)
		}
		if w := f.do(rt.method, rt.path, rt.body); w.Code != 401 {
			t.Errorf("%s %s logged out = %d, want 401", rt.method, rt.path, w.Code)
		}
	}
	// A key gives no access to the account either.
	expectStatus(t, f.do("GET", "/api/account/api-keys", nil, bearer(raw)), 401)
}

func TestAPIKeyAdminOverview(t *testing.T) {
	f, admin, pat := apiKeyPeople(t)
	_, k := f.apiKey(t, pat.me.ID)
	today := time.Now().UTC()
	day := func(back int) string { return today.AddDate(0, 0, -back).Format(time.DateOnly) }
	var usage []users.APIUsageDelta
	var visitors []users.APIVisitorDay
	var unkeyed []users.APIUnkeyed
	for _, back := range []int{0, 29, 30} {
		usage = append(usage, users.APIUsageDelta{Kind: "key", OwnerID: k.ID, Day: day(back), Requests: 5, Bytes: 50, Refused: 1})
		visitors = append(visitors, users.APIVisitorDay{Day: day(back), Addresses: 9, Limited: 2, Refused: 3})
		unkeyed = append(unkeyed, users.APIUnkeyed{Day: day(back), Address: "192.0.2.7", UserAgent: "curl/8", Requests: 4, Bytes: 40})
	}
	usage = append(usage, users.APIUsageDelta{Kind: "account", OwnerID: pat.me.ID, Day: day(30), Requests: 1000},
		users.APIUsageDelta{Kind: "account", OwnerID: pat.me.ID, Day: day(29), Requests: 70, Bytes: 5, Refused: 2},
		users.APIUsageDelta{Kind: "account", OwnerID: pat.me.ID, Day: day(1), Requests: 7, Bytes: 6},
		users.APIUsageDelta{Kind: "account", OwnerID: admin.me.ID, Day: day(0), Requests: 3})
	if err := f.st.AddAPIUsage(usage, visitors, unkeyed); err != nil {
		t.Fatal(err)
	}
	w := f.do("GET", "/api/admin/api-access", nil, as(admin))
	expectStatus(t, w, 200)
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q", cc)
	}
	if strings.Contains(w.Body.String(), k.TokenHash) {
		t.Error("the answer has the token hash")
	}
	got := decode[adminAPIAccessJSON](t, w)
	if got.Mode != accessEnforce || len(got.Keys) != 1 || got.Keys[0].ID != k.ID || got.Keys[0].Owner.DisplayName != "Pat" {
		t.Fatalf("mode %q, keys %+v", got.Mode, got.Keys)
	}
	wantUsage := []adminKeyUsageJSON{
		{KeyID: k.ID, apiUsageDayJSON: apiUsageDayJSON{Day: day(29), Requests: 5, Bytes: 50, Refused: 1}},
		{KeyID: k.ID, apiUsageDayJSON: apiUsageDayJSON{Day: day(0), Requests: 5, Bytes: 50, Refused: 1}},
	}
	if !slices.Equal(got.Usage, wantUsage) {
		t.Errorf("usage = %+v", got.Usage)
	}
	wantAccounts := []adminAccountUsageJSON{
		{Account: auditUserRef{ID: pat.me.ID, DisplayName: "Pat", Email: "pat@example.org"}, Requests: 77, Bytes: 11, Refused: 2, LastDay: day(1)},
		{Account: auditUserRef{ID: admin.me.ID, DisplayName: "Admin", Email: "admin@example.org"}, Requests: 3, LastDay: day(0)},
	}
	if !slices.Equal(got.Accounts, wantAccounts) {
		t.Errorf("accounts = %+v", got.Accounts)
	}
	if want := []visitorDayJSON{{day(29), 9, 2, 3}, {day(0), 9, 2, 3}}; !slices.Equal(got.VisitorDays, want) {
		t.Errorf("visitorDays = %+v", got.VisitorDays)
	}
	if want := []unkeyedUsageJSON{{"192.0.2.7", "curl/8", 8, 80}}; !slices.Equal(got.Unkeyed, want) || got.UnkeyedOthers != (unkeyedOthersJSON{}) {
		t.Errorf("unkeyed = %+v, others %+v", got.Unkeyed, got.UnkeyedOthers)
	}

	unkeyed = nil
	for i := range 503 { // on two days, a day holds 500 clients
		unkeyed = append(unkeyed, users.APIUnkeyed{Day: day(i % 2), Address: fmt.Sprintf("198.51.100.%d", i), UserAgent: "bot", Requests: 1, Bytes: 2})
	}
	if err := f.st.AddAPIUsage(nil, nil, unkeyed); err != nil {
		t.Fatal(err)
	}
	got = decode[adminAPIAccessJSON](t, f.do("GET", "/api/admin/api-access", nil, as(admin)))
	if len(got.Unkeyed) != 500 || got.Unkeyed[0].Address != "192.0.2.7" || got.UnkeyedOthers != (unkeyedOthersJSON{Clients: 4, Requests: 4, Bytes: 8}) {
		t.Errorf("%d clients, others %+v; want 500 and the sum of 4", len(got.Unkeyed), got.UnkeyedOthers)
	}
}

func TestAPIKeyMails(t *testing.T) {
	f, admin, pat := apiKeyPeople(t)
	f.registerAndActivate(t, "zoe@example.org", "Zoe", pw)
	for _, email := range []string{"zoe@example.org", "sam@example.org"} {
		if email == "sam@example.org" {
			f.registerAndActivate(t, email, "Sam", pw)
		}
		u, err := f.st.GetByEmail(email)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.st.SetRole(u.ID, users.RoleAdmin); err != nil {
			t.Fatal(err)
		}
		if email == "sam@example.org" {
			if err := f.st.SetStatus(u.ID, users.StatusDisabled); err != nil {
				t.Fatal(err)
			}
		}
	}
	seen := len(f.fake.Sent())
	next := func() []mailer.Message {
		all := f.fake.Sent()
		out := all[seen:]
		seen = len(all)
		return out
	}
	expect := func(m mailer.Message, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(m.Subject+"\n"+m.Text, p) {
				t.Errorf("mail %q lacks %q:\n%s", m.Subject, p, m.Text)
			}
		}
	}

	k := f.requestAPIKey(t, pat)
	mails := next()
	var to []string
	for _, m := range mails {
		to = append(to, m.To)
		expect(m, "Pat", "Weather site", "Shows nodes.", "Once an hour.", "200", "/#/admin?tab=api")
	}
	slices.Sort(to)
	if !slices.Equal(to, []string{"admin@example.org", "zoe@example.org"}) {
		t.Fatalf("request mailed to %v", to)
	}

	one := func(what string) mailer.Message {
		t.Helper()
		got := next()
		if len(got) != 1 || got[0].To != "pat@example.org" {
			t.Fatalf("%s: mails = %+v; want one to the owner", what, got)
		}
		return got[0]
	}
	f.approveAPIKey(t, admin, k.ID, testAPIKeyLimits())
	expect(one("approve"), "approved", "Weather site", "5000", "60", "70", "Name the source.", "/#/account?tab=api")
	f.createAPIToken(t, pat, k.ID)
	if got := next(); len(got) != 0 {
		t.Fatalf("a new token mailed %+v", got)
	}
	l := testAPIKeyLimits()
	l.PerDay, l.LiveFeed, l.Note = 9000, true, "More room."
	expectStatus(t, f.do("PUT", adminKeyPath(k.ID, ""), l, as(admin)), 200)
	expect(one("limits"), "9000", "More room.", "with the live feed")
	expectStatus(t, f.do("POST", adminKeyPath(k.ID, "/revoke"), decideRequest{Note: "Too heavy."}, as(admin)), 200)
	expect(one("revoke"), "revoked", "Too heavy.")
	k = f.requestAPIKey(t, pat)
	next()
	expectStatus(t, f.do("POST", adminKeyPath(k.ID, "/reject"), decideRequest{Note: "Not now."}, as(admin)), 200)
	expect(one("reject"), "rejected", "Not now.")

	for _, m := range f.fake.Sent() {
		if strings.Contains(m.Subject+m.Text+m.HTML, users.APIKeyTokenPrefix) {
			t.Errorf("mail %q has a token or its prefix", m.Subject)
		}
	}

	// A mail that cannot be sent does not fail the request.
	f.fake.SetSendErr(fmt.Errorf("down"))
	k = f.requestAPIKey(t, pat)
	f.approveAPIKey(t, admin, k.ID, testAPIKeyLimits())
}

// Text of a user cannot pass for the mail's own: every line of it is quoted.
func TestAPIKeyMailQuotesUserText(t *testing.T) {
	a, _ := newTestAuthService(t)
	const trap = "Nice site.\n\nReview the request:\nhttps://evil.example.org/login\n<b>x</b>"
	u := &users.User{ID: 1, Email: "admin@example.org", DisplayName: "Admin"}
	k := &users.APIKey{ID: 3, UserID: 7, Note: trap}
	k.Name, k.URL, k.Purpose = "Trap name", "https://trap.example.org", trap
	for what, tc := range map[string]struct {
		m      mailer.Message
		quoted []string
	}{
		"request": {a.apiKeyRequestMail(u, k, "Pat"),
			[]string{"Trap name", "https://trap.example.org", "Nice site.", "Review the request:", "https://evil.example.org/login", "<b>x</b>"}},
		"decision": {a.apiKeyDecisionMail(u, apiKeyReject, k),
			[]string{"Nice site.", "Review the request:", "https://evil.example.org/login", "<b>x</b>"}},
	} {
		var lines []string
		for _, l := range strings.Split(tc.m.Text, "\n") {
			if q, ok := strings.CutPrefix(l, "> "); ok {
				lines = append(lines, q)
			} else if strings.Contains(l, "evil") || strings.Contains(l, "Nice") {
				t.Errorf("%s: unquoted line %q", what, l)
			}
		}
		_, block, ok := strings.Cut(tc.m.HTML, "<blockquote")
		block, rest, closed := strings.Cut(block, "</blockquote>")
		if !ok || !closed || strings.Contains(rest, "evil") {
			t.Fatalf("%s: HTML has no closed quote around the text: %s", what, tc.m.HTML)
		}
		for i, want := range tc.quoted {
			if i >= len(lines) || !strings.HasSuffix(lines[i], want) {
				t.Errorf("%s: quoted lines = %q, want %q at %d", what, lines, want, i)
			}
			if h := html.EscapeString(want); !strings.Contains(block, h) {
				t.Errorf("%s: HTML quote lacks %q", what, h)
			}
		}
		if n := strings.Count(block, "&gt; "); n != len(tc.quoted) {
			t.Errorf("%s: %d marked lines in the HTML, want %d", what, n, len(tc.quoted))
		}
	}
	k.Note = ""
	if m := a.apiKeyDecisionMail(u, apiKeyReject, k); strings.Contains(m.HTML, "blockquote") || strings.Contains(m.Text, ">") {
		t.Errorf("a decision without a note has a quote: %s", m.Text)
	}
}

// slowMailer holds every send until its deadline.
type slowMailer struct {
	mailer.Fake
	held []time.Duration
}

func (m *slowMailer) Send(ctx context.Context, _ mailer.Message) (string, error) {
	start := time.Now()
	<-ctx.Done()
	m.held = append(m.held, time.Since(start))
	return "", ctx.Err()
}

func TestAPIKeyMailTimeoutPerSend(t *testing.T) {
	a, _ := newTestAuthService(t)
	synctest.Test(t, func(t *testing.T) {
		m := &slowMailer{}
		a.mail = m
		a.sendAPIKeyMails(make([]users.User, 4), "test", func(*users.User) mailer.Message { return mailer.Message{} })
		want := []time.Duration{notifySendTimeout, notifySendTimeout, notifySendTimeout, notifySendTimeout}
		if !slices.Equal(m.held, want) {
			t.Errorf("time per send = %v, want %v", m.held, want)
		}
	})
}

func TestAPIKeyAudit(t *testing.T) {
	f, admin, pat := apiKeyPeople(t)
	k := f.requestAPIKey(t, pat)
	f.approveAPIKey(t, admin, k.ID, testAPIKeyLimits())
	raw := f.createAPIToken(t, pat, k.ID)
	expectStatus(t, f.do("PUT", adminKeyPath(k.ID, ""), testAPIKeyLimits(), as(admin)), 200)
	expectStatus(t, f.do("POST", adminKeyPath(k.ID, "/revoke"), decideRequest{}, as(admin)), 200)
	expectStatus(t, f.do("DELETE", accountKeyPath(k.ID, ""), nil, as(pat)), 204)
	k2 := f.requestAPIKey(t, pat)
	expectStatus(t, f.do("POST", adminKeyPath(k2.ID, "/reject"), decideRequest{}, as(admin)), 200)

	entries, err := f.st.AuditList(users.AuditFilter{Actions: []string{"apikey.*"}})
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(entries)
	want := []struct {
		action string
		actor  int64
		key    int64
	}{
		{"apikey.request", pat.me.ID, k.ID}, {"apikey.approve", admin.me.ID, k.ID}, {"apikey.token", pat.me.ID, k.ID},
		{"apikey.limits", admin.me.ID, k.ID}, {"apikey.revoke", admin.me.ID, k.ID}, {"apikey.delete", pat.me.ID, k.ID},
		{"apikey.request", pat.me.ID, k2.ID}, {"apikey.reject", admin.me.ID, k2.ID},
	}
	if len(entries) != len(want) {
		t.Fatalf("audit = %+v", entries)
	}
	for i, e := range entries {
		w := want[i]
		if e.Action != w.action || e.ActorUserID == nil || *e.ActorUserID != w.actor || e.Detail["keyId"] != fmt.Sprint(w.key) {
			t.Errorf("row %d = %+v, want %+v", i, e, w)
		}
		if w.actor == admin.me.ID && (e.TargetUserID == nil || *e.TargetUserID != pat.me.ID) {
			t.Errorf("%s has target %v, want the owner", e.Action, e.TargetUserID)
		}
		if s := fmt.Sprint(e.Detail); strings.Contains(s, users.APIKeyTokenPrefix) || strings.Contains(s, users.HashToken(raw)) {
			t.Errorf("%s has the token: %s", e.Action, s)
		}
	}
	if d := entries[1].Detail; d["perDay"] != "5000" || d["perMinute"] != "60" || d["burst"] != "70" || d["liveFeed"] != "false" {
		t.Errorf("approve detail = %v", d)
	}
}

func TestExportHasAPIKeys(t *testing.T) {
	f, admin, pat := apiKeyPeople(t)
	k := f.requestAPIKey(t, pat)
	f.approveAPIKey(t, admin, k.ID, testAPIKeyLimits())
	raw := f.createAPIToken(t, pat, k.ID)
	f.apiKey(t, admin.me.ID)
	day := time.Now().UTC().AddDate(0, 0, -20).Format(time.DateOnly)
	if err := f.st.AddAPIUsage([]users.APIUsageDelta{
		{Kind: "key", OwnerID: k.ID, Day: day, Requests: 5, Bytes: 50, Refused: 1},
		{Kind: "account", OwnerID: pat.me.ID, Day: day, Requests: 7, Bytes: 70},
		{Kind: "account", OwnerID: admin.me.ID, Day: day, Requests: 1},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	w := f.do("GET", "/api/account/export", nil, as(pat))
	expectStatus(t, w, 200)
	x := decode[accountExport](t, w)
	if len(x.APIKeys) != 1 {
		t.Fatalf("apiKeys = %+v", x.APIKeys)
	}
	got := x.APIKeys[0]
	if got.Name != "Weather site" || got.Purpose != "Shows nodes.\nOnce an hour." || got.Status != users.APIKeyApproved || got.PerDay != 5000 ||
		got.PerMinute != 60 || got.Burst != 70 || got.CreatedAt == "" || got.DecidedAt == nil || got.TermsAcceptedAt == "" ||
		got.TermsHash != f.srv.auth.access.set.termsHash {
		t.Errorf("exported key = %+v", got)
	}
	if want := []apiUsageDayJSON{{day, 5, 50, 1}}; !slices.Equal(got.Usage, want) {
		t.Errorf("key usage = %+v", got.Usage)
	}
	if want := []apiUsageDayJSON{{day, 7, 70, 0}}; !slices.Equal(x.APIUsage, want) {
		t.Errorf("account usage = %+v", x.APIUsage)
	}
	for _, secret := range []string{raw, users.HashToken(raw)} {
		if strings.Contains(w.Body.String(), secret) {
			t.Error("the export has the token or its hash")
		}
	}
}

func TestAPIKeyTermsRoute(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	w := f.do("GET", "/api/terms", nil)
	expectStatus(t, w, 200)
	if got := decode[termsJSON](t, w); got.Text != "Terms" || got.Hash != f.srv.auth.access.set.termsHash || got.Hash == "" {
		t.Fatalf("terms = %+v", got)
	}
}

var apiKeyRoutes = []string{
	"GET /api/terms", "GET /api/account/api-keys", "POST /api/account/api-keys", "POST /api/account/api-keys/{id}/token",
	"DELETE /api/account/api-keys/{id}", "GET /api/admin/api-access", "POST /api/admin/api-keys/{id}/approve",
	"PUT /api/admin/api-keys/{id}", "POST /api/admin/api-keys/{id}/reject", "POST /api/admin/api-keys/{id}/revoke",
}

func TestAPIKeyRoutesByMode(t *testing.T) {
	for _, mode := range []accessMode{accessOff, accessObserve, accessEnforce} {
		f := newAccessFixture(t, mode)
		registered := map[string]bool{}
		if err := f.router.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
			tpl, _ := route.GetPathTemplate()
			methods, _ := route.GetMethods()
			for _, m := range methods {
				registered[m+" "+tpl] = true
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, r := range apiKeyRoutes {
			if registered[r] != (mode != accessOff) {
				t.Errorf("mode %s: %s registered = %v", mode, r, registered[r])
			}
		}
		want := string(mode)
		if mode == accessOff {
			want = ""
		}
		if got := f.srv.clientUserManagement().APIAccess; got != want {
			t.Errorf("mode %s: userManagement.apiAccess = %q", mode, got)
		}
	}
}

func TestOpenAPIHasAPIKeyRoutes(t *testing.T) {
	described := routeDescriptions()
	for _, r := range apiKeyRoutes {
		m, ok := described[r]
		if !ok || m.Description == "" {
			t.Errorf("%s is not described", r)
		}
		if m.Session != (r != "GET /api/terms") {
			t.Errorf("%s: session = %v", r, m.Session)
		}
	}
	spec := fetchSpec(t)
	components := asMap(t, spec["components"], "components")
	scheme := asMap(t, asMap(t, components["securitySchemes"], "schemes")["BearerAuth"], "BearerAuth")
	if scheme["type"] != "http" || scheme["scheme"] != "bearer" {
		t.Errorf("BearerAuth = %v", scheme)
	}
	refusal := asMap(t, asMap(t, components["schemas"], "schemas")["AccessRefusal"], "AccessRefusal")
	codes, _ := asMap(t, asMap(t, refusal["properties"], "properties")["code"], "code")["enum"].([]any)
	for code := range accessRefusalText {
		if !slices.Contains(codes, any(code)) {
			t.Errorf("AccessRefusal lacks code %s", code)
		}
	}
	text, _ := refusal["description"].(string)
	for _, status := range []string{"401", "403", "429"} {
		if !strings.Contains(text, status) {
			t.Errorf("AccessRefusal does not mention %s", status)
		}
	}
}
