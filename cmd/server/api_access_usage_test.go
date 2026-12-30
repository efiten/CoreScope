package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/meshcore-analyzer/users"
)

// fakeClock puts the gate at the start of the next UTC day. Sessions keep the
// real clock of users.db, so the fake one stays close to it.
func (f *authFixture) fakeClock() *time.Time {
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
	f.srv.auth.access.now = func() time.Time { return now }
	return &now
}

// visitor is a request modifier with a pass issued at the gate's clock.
func (f *authFixture) visitor() reqMod {
	value, _ := f.srv.auth.access.passes.issue()
	return cookie(visitorCookieName, value)
}

func (f *authFixture) flush(t *testing.T) {
	t.Helper()
	if err := f.srv.auth.access.flush(); err != nil {
		t.Fatal(err)
	}
}

func expectServed(t *testing.T, w *httptest.ResponseRecorder, what string) {
	t.Helper()
	if w.Code != 200 {
		t.Fatalf("%s = %d %s", what, w.Code, w.Body)
	}
}

func expectLimited(t *testing.T, w *httptest.ResponseRecorder, code string) time.Duration {
	t.Helper()
	if w.Code != 429 || refusalCode(w) != code {
		t.Fatalf("answer = %d %q, want 429 %q", w.Code, refusalCode(w), code)
	}
	if b := decode[accessRefusal](t, w); b.Error == "" || !strings.HasPrefix(b.Docs, testBase+"/") {
		t.Fatalf("body = %+v", b)
	}
	secs, err := strconv.Atoi(w.Header().Get("Retry-After"))
	if err != nil || secs < 1 {
		t.Fatalf("Retry-After = %q", w.Header().Get("Retry-After"))
	}
	return time.Duration(secs) * time.Second
}

func usageOf(t *testing.T, st *users.Store, kind string) []users.APIUsageDelta {
	t.Helper()
	got, err := st.APIUsageSince(kind, "2000-01-01")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func visitorDaysOf(t *testing.T, st *users.Store) []users.APIVisitorDay {
	t.Helper()
	got, err := st.APIVisitorDaysSince("2000-01-01")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func unkeyedOf(t *testing.T, st *users.Store) []users.APIUnkeyed {
	t.Helper()
	got, _, err := st.APIUnkeyedSince("2000-01-01", 100000)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestVisitorDailyLimit(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	now := f.fakeClock()
	day := now.Format(time.DateOnly)
	v := f.visitor()
	for i := range 1000 {
		expectServed(t, f.do("GET", "/api/nodes", nil, v), fmt.Sprint("request ", i+1))
		*now = now.Add(time.Minute)
	}
	w := f.do("GET", "/api/nodes", nil, v)
	midnight := now.Truncate(24 * time.Hour).Add(24 * time.Hour)
	if wait := expectLimited(t, w, codeDailyLimit); wait != midnight.Sub(*now) {
		t.Errorf("Retry-After = %v, want %v", wait, midnight.Sub(*now))
	}
	expectServed(t, f.do("GET", "/api/stats", nil, v), "polling after the daily limit")
	expectServed(t, f.do("GET", "/api/nodes", nil, v, fromIP("198.51.100.7")), "another address")

	*now = midnight
	v = f.visitor()
	expectServed(t, f.do("GET", "/api/nodes", nil, v), "the next day")
	// The totals of the day that ended are kept.
	f.flush(t)
	want := []users.APIVisitorDay{
		{Day: day, Addresses: 2, Limited: 1, Refused: 1},
		{Day: midnight.Format(time.DateOnly), Addresses: 1},
	}
	if got := visitorDaysOf(t, f.st); !slices.Equal(got, want) {
		t.Errorf("visitor days = %+v, want %+v", got, want)
	}
}

// sinceQuery is what the live page sends for the timeline: toISOString.
func sinceQuery(at time.Time) string {
	return "/api/packets/timestamps?since=" + url.QueryEscape(at.UTC().Format("2006-01-02T15:04:05.000Z"))
}

// polledURLs are what an open tab asks for again by itself, at now.
func polledURLs(now time.Time) []string {
	return []string{
		"/api/stats", "/api/mqtt/status", "/api/observers", "/api/observers/clock-skew",
		"/api/observers/metrics/summary?window=1h",
		"/api/scope-stats?window=1h", "/api/scope-stats?window=24h", "/api/scope-stats?window=7d",
		"/api/analytics/roles", "/api/ducting",
		"/api/perf", "/api/perf/io", "/api/perf/sqlite", "/api/perf/write-sources",
		sinceQuery(now.Add(-time.Hour)), sinceQuery(now.Add(-24 * time.Hour)),
		sinceQuery(now.Add(-24*time.Hour - time.Minute)), // the clock of the browser is behind
	}
}

func TestPollingRoutesSkipTheDay(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	a := f.srv.auth.access
	now := f.fakeClock()
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	raw, k := f.apiKeyWith(t, alice.me.ID, users.APIKeyLimits{PerDay: 1000, PerMinute: 1000, Burst: 1000})
	const visitorIP = "203.0.113.10"
	aliceID, keyID := strconv.FormatInt(alice.me.ID, 10), strconv.FormatInt(k.ID, 10)

	seen := map[string]bool{}
	for i := range polledURLs(*now) {
		*now = now.Add(10 * time.Minute) // both buckets are full again
		path := polledURLs(*now)[i]
		route, _, _ := strings.Cut(path, "?")
		seen[route] = true
		v := f.visitor()
		for name, who := range map[string]struct {
			mod   reqMod
			burst int
			used  func() int
		}{
			"visitor": {v, 240, func() int { return a.visitorDay.used[visitorIP] }},
			"account": {as(alice), 300, func() int { return a.accountDay.used[aliceID] }},
		} {
			// The gate is what is tested, not the handlers: some answer 404 or
			// 503 on this fixture.
			for n := range who.burst {
				if w := f.do("GET", path, nil, who.mod); w.Code == 401 || w.Code == 429 {
					t.Fatalf("%s, %s, request %d = %d %q", path, name, n+1, w.Code, refusalCode(w))
				}
			}
			expectLimited(t, f.do("GET", path, nil, who.mod), codeRateLimit)
			if n := who.used(); n != 0 {
				t.Errorf("%s, %s: used %d of the day", path, name, n)
			}
		}
		f.do("GET", path, nil, bearer(raw))
		if n := a.keyDay.used[keyID]; n != i+1 {
			t.Errorf("%s: the key used %d of its day, want %d", path, n, i+1)
		}
	}
	if len(minuteOnly) != len(seen) {
		t.Errorf("%d routes skip the day, this test knows %d", len(minuteOnly), len(seen))
	}
}

// Only the exact path with the exact query of the site skips the day.
func TestOtherRequestsUseTheDay(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	now := f.fakeClock()
	v := f.visitor()
	paths := []string{
		"/api/observers/abc", "/api/observers/abc/metrics", "/api/observers/", "/api/perf/other", "/api/scope-stats/x",
		"/api/packets", "/api/nodes", "/api/channels", "/api/analytics/rf",
		"/api/perf?mem=1", "/api/stats?window=1h",
		"/api/observers/metrics/summary", "/api/observers/metrics/summary?window=720h",
		"/api/observers/metrics/summary?window=100000h", "/api/observers/metrics/summary?window=1h&region=AAA",
		"/api/scope-stats", "/api/scope-stats?window=30d", "/api/scope-stats?window=",
		"/api/packets/timestamps", "/api/packets/timestamps?since=", "/api/packets/timestamps?since=0",
		"/api/packets/timestamps?since=yesterday", "/api/packets/timestamps?since=%zz",
		"/api/packets/timestamps?since=2020-01-01T00:00:00.000Z",
		// Later than now minus 24 h, but the handler compares text.
		"/api/packets/timestamps?since=" + url.QueryEscape(now.Add(-30*time.Hour).UTC().Format("2006-01-02T15:04:05.000")+"-12:00"),
		sinceQuery(now.Add(-24*time.Hour - 10*time.Minute)),
	}
	for _, p := range polledURLs(*now) {
		route, query, _ := strings.Cut(p, "?")
		paths = append(paths, route+"?x=1")
		if query != "" {
			paths = append(paths, p+"&"+query, p+"&x=1", p+"&", route+"?&"+query)
		}
	}
	for i, path := range paths {
		*now = now.Add(time.Second) // keeps the minute limit out of it
		f.do("GET", path, nil, v)
		if n := f.srv.auth.access.visitorDay.used["203.0.113.10"]; n != i+1 {
			t.Fatalf("after %s the day count is %d, want %d", path, n, i+1)
		}
	}
}

func TestVisitorBurst(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	now := f.fakeClock()
	v := f.visitor()
	for i := range 240 {
		expectServed(t, f.do("GET", "/api/nodes", nil, v), fmt.Sprint("request ", i+1))
	}
	if wait := expectLimited(t, f.do("GET", "/api/nodes", nil, v), codeRateLimit); wait != time.Second {
		t.Errorf("Retry-After = %v", wait)
	}
	if n := f.srv.auth.access.visitorDay.used["203.0.113.10"]; n != 240 {
		t.Errorf("day count = %d, want 240", n)
	}
	*now = now.Add(time.Second) // 120/min is 2 per second
	for range 2 {
		expectServed(t, f.do("GET", "/api/nodes", nil, v), "after a second")
	}
	expectLimited(t, f.do("GET", "/api/nodes", nil, v), codeRateLimit)
}

func TestVisitorsBehindTrustedProxy(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	f.fakeClock()
	f.srv.auth.ipr = &wsLimiter{trustedProxies: parseCIDRList([]string{"10.0.0.0/8"}, "test")}
	v := f.visitor()
	get := func(xff string) *httptest.ResponseRecorder {
		return f.do("GET", "/api/nodes", nil, v, fromIP("10.0.0.1"), header("X-Forwarded-For", xff))
	}
	for i := range 240 {
		expectServed(t, get(fmt.Sprintf("192.0.2.%d, 203.0.113.99", i)), "forged entry")
	}
	expectLimited(t, get("192.0.2.250, 203.0.113.99"), codeRateLimit)

	for i := range 240 {
		expectServed(t, get(fmt.Sprintf("2001:db8:1:2::%x", i+1)), "IPv6")
	}
	expectLimited(t, get("2001:db8:1:2:ffff::1"), codeRateLimit)
	expectServed(t, get("2001:db8:1:3::1"), "another /64")
}

func TestIndistinctVisitorsUnlimited(t *testing.T) {
	logs := captureLogBuf(t)
	f := newAccessFixture(t, accessEnforce)
	f.fakeClock()
	v := f.visitor()
	for range 1100 {
		expectServed(t, f.do("GET", "/api/nodes", nil, v, fromIP("192.168.1.5")), "private peer")
	}
	expectStatus(t, f.do("POST", "/api/visitor-pass", nil, fromIP("192.168.1.5")), 204)
	const warning = "rate limits by IP are off"
	if n := strings.Count(logs.String(), warning); n != 1 {
		t.Errorf("%d warnings: %s", n, logs)
	}

	// POST /api/visitor-pass warns by itself too.
	logs.Reset()
	f = newAccessFixture(t, accessEnforce)
	expectStatus(t, f.do("POST", "/api/visitor-pass", nil, fromIP("192.168.1.5")), 204)
	if n := strings.Count(logs.String(), warning); n != 1 {
		t.Errorf("visitor-pass: %d warnings", n)
	}
}

func TestAccountLimits(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	f.srv.auth.access.set.account.perDay = 301
	now := f.fakeClock()
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	bob := f.registerAndActivate(t, "bob@example.org", "Bob", pw)
	for i := range 300 {
		// One account has one limit, whatever its address.
		expectServed(t, f.do("GET", "/api/nodes", nil, as(alice), fromIP(fmt.Sprintf("198.51.100.%d", i%250+1))), "account")
	}
	expectLimited(t, f.do("GET", "/api/nodes", nil, as(alice)), codeRateLimit)
	expectServed(t, f.do("GET", "/api/nodes", nil, as(bob)), "another account")
	*now = now.Add(time.Minute)
	expectServed(t, f.do("GET", "/api/nodes", nil, as(alice)), "after a minute")
	expectLimited(t, f.do("GET", "/api/nodes", nil, as(alice)), codeDailyLimit)

	f.flush(t)
	got := usageOf(t, f.st, "account")
	if len(got) != 2 || got[0].OwnerID != alice.me.ID || got[0].Requests != 301 || got[0].Refused != 2 || got[1].Requests != 1 {
		t.Errorf("usage = %+v", got)
	}
}

func TestOperatorAndOpenRoutesUnlimited(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	f.fakeClock()
	v := f.visitor()
	for range 400 {
		expectServed(t, f.do("GET", "/api/nodes", nil, header("X-API-Key", testAPIKey)), "operator")
		expectServed(t, f.do("GET", "/api/healthz", nil, v), "open route")
	}
	if n := len(f.srv.auth.access.visitorDay.used); n != 0 {
		t.Errorf("%d addresses counted", n)
	}
}

func TestKeyLimits(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	now := f.fakeClock()
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	limits := users.APIKeyLimits{PerDay: 100, PerMinute: 1, Burst: 10}
	one, _ := f.apiKeyWith(t, alice.me.ID, limits)
	two, _ := f.apiKeyWith(t, alice.me.ID, limits)
	get := func(raw string) *httptest.ResponseRecorder { return f.do("GET", "/api/nodes", nil, bearer(raw)) }
	for range 10 {
		expectServed(t, get(one), "burst")
	}
	if wait := expectLimited(t, get(one), codeRateLimit); wait != time.Minute {
		t.Errorf("Retry-After = %v", wait)
	}
	expectServed(t, get(two), "the other key")
	*now = now.Add(time.Minute)
	expectServed(t, get(one), "after a minute")
	expectLimited(t, get(one), codeRateLimit)
}

// A reload does not refill a bucket, also not after a new token. New limits
// apply to the bucket.
func TestKeyBucketSurvivesReload(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	now := f.fakeClock()
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	raw, k := f.apiKeyWith(t, alice.me.ID, users.APIKeyLimits{PerDay: 100, PerMinute: 1, Burst: 3})
	get := func() *httptest.ResponseRecorder { return f.do("GET", "/api/nodes", nil, bearer(raw)) }
	for range 3 {
		expectServed(t, get(), "burst")
	}
	f.reloadKeys(t)
	expectLimited(t, get(), codeRateLimit)
	var err error
	if raw, _, err = f.st.IssueAPIKeyToken(alice.me.ID, k.ID); err != nil {
		t.Fatal(err)
	}
	f.reloadKeys(t)
	expectLimited(t, get(), codeRateLimit)

	if _, err := f.st.SetAPIKeyLimits(k.ID, users.APIKeyLimits{PerDay: 100, PerMinute: 60, Burst: 5}, ""); err != nil {
		t.Fatal(err)
	}
	f.reloadKeys(t)
	*now = now.Add(time.Minute)
	for range 5 {
		expectServed(t, get(), "new burst")
	}
	if wait := expectLimited(t, get(), codeRateLimit); wait != time.Second {
		t.Errorf("Retry-After = %v", wait)
	}
}

func TestFailedKeyReloadIsRetried(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	raw, _ := f.apiKey(t, alice.me.ID)
	f.breakTable(t, "api_keys")
	f.srv.auth.access.accountChanged(alice.me.ID)
	expectStatus(t, f.do("GET", "/api/nodes", nil, bearer(raw)), 401)
	f.execDB(t, `ALTER TABLE api_keys_broken RENAME TO api_keys`)
	f.srv.auth.access.tick()
	expectStatus(t, f.do("GET", "/api/nodes", nil, bearer(raw)), 200)
}

func TestKeyDaySurvivesRestart(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	now := f.fakeClock()
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	raw, _ := f.apiKeyWith(t, alice.me.ID, users.APIKeyLimits{PerDay: 5, PerMinute: 60, Burst: 60})
	get := func(path string) *httptest.ResponseRecorder { return f.do("GET", path, nil, bearer(raw)) }
	expectServed(t, get("/api/nodes"), "before")
	expectServed(t, get("/api/nodes"), "before")
	expectServed(t, get("/api/stats"), "a key's polling counts")
	f.flush(t)

	old := f.srv.auth.access
	f.srv.auth.access = newAPIAccess(f.st, old.set, old.passes.key)
	f.srv.auth.access.now = old.now
	if err := f.srv.auth.access.start(); err != nil {
		t.Fatal(err)
	}
	expectServed(t, get("/api/nodes"), "after")
	expectServed(t, get("/api/nodes"), "after")
	expectLimited(t, get("/api/nodes"), codeDailyLimit)
	*now = now.Add(24 * time.Hour)
	expectServed(t, get("/api/nodes"), "the next day")
}

func TestObserveServesEverything(t *testing.T) {
	f := newAccessFixture(t, accessObserve)
	rows := accessRows(t, f)
	refused := int64(0)
	for _, row := range rows {
		w := f.do("GET", "/api/nodes", nil, append(row.mods, header("User-Agent", "Tool\x07/1.0"))...)
		if w.Code != 200 {
			t.Errorf("%s = %d", row.name, w.Code)
		}
		notice := w.Header().Get("X-CoreScope-API-Notice")
		if row.name == "expired pass, same-origin browser" {
			refused++
			continue // TestObserveRenewsPass
		}
		if row.code == "" {
			if notice != "" {
				t.Errorf("%s: notice %q", row.name, notice)
			}
			continue
		}
		refused++
		if !strings.Contains(notice, "2027-02-01") || !strings.Contains(notice, testBase+"/") {
			t.Errorf("%s: notice %q", row.name, notice)
		}
	}
	f.flush(t)
	want := []users.APIUnkeyed{
		{Address: "203.0.113.10", UserAgent: "Tool/1.0", Requests: refused - 2},
		{UserAgent: users.UnkeyedExpiredPass, Requests: 2},
	}
	if got := unkeyedOf(t, f.st); !slices.Equal(got, want) {
		t.Errorf("unkeyed = %+v, want %+v", got, want)
	}
	if got := visitorDaysOf(t, f.st); len(got) != 1 || got[0].Refused != refused || got[0].Addresses != 1 {
		t.Errorf("visitor days = %+v, want %d refused", got, refused)
	}
}

// Over a limit, observe serves the request and counts it as refused.
func TestObserveCountsWhatItWouldRefuse(t *testing.T) {
	f := newAccessFixture(t, accessObserve)
	f.fakeClock()
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	raw, _ := f.apiKeyWith(t, alice.me.ID, users.APIKeyLimits{PerDay: 2, PerMinute: 60, Burst: 60})
	v := f.visitor()
	for range 5 {
		expectServed(t, f.do("GET", "/api/nodes", nil, bearer(raw)), "key")
	}
	for range 243 {
		w := f.do("GET", "/api/nodes", nil, v)
		expectServed(t, w, "visitor")
		if w.Header().Get("X-CoreScope-API-Notice") != "" {
			t.Fatal("notice for a visitor")
		}
	}
	f.flush(t)
	if got := usageOf(t, f.st, "key"); len(got) != 1 || got[0].Requests != 2 || got[0].Refused != 3 {
		t.Errorf("key usage = %+v", got)
	}
	if got := visitorDaysOf(t, f.st); len(got) != 1 || got[0].Refused != 3 {
		t.Errorf("visitor days = %+v", got)
	}
}

func TestDayCounterBounded(t *testing.T) {
	logs := captureLogBuf(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	d := newDayCounter("visitors")
	for i := range 100_000 {
		if ok, _ := d.take(strconv.Itoa(i), 1, now); !ok {
			t.Fatalf("key %d refused", i)
		}
	}
	for range 3 {
		if ok, _ := d.take("new", 1, now); !ok {
			t.Fatal("new key refused")
		}
	}
	if len(d.used) != 100_000 {
		t.Errorf("%d keys", len(d.used))
	}
	if ok, reset := d.take("7", 1, now); ok || reset != 12*time.Hour {
		t.Errorf("known key = %v %v", ok, reset)
	}
	if n := strings.Count(logs.String(), "\n"); n != 1 {
		t.Errorf("%d warnings: %s", n, logs)
	}
	now = now.Add(12 * time.Hour)
	if ok, _ := d.take("new", 1, now); !ok || len(d.used) != 1 {
		t.Errorf("next day: %v, %d keys", ok, len(d.used))
	}
}

func TestUsageKeptWhenFlushFails(t *testing.T) {
	f := newAccessFixture(t, accessObserve)
	f.fakeClock()
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	raw, _ := f.apiKey(t, alice.me.ID)
	round := func() {
		expectServed(t, f.do("GET", "/api/nodes", nil, bearer(raw)), "key")
		expectServed(t, f.do("GET", "/api/nodes", nil, f.visitor()), "visitor")
		expectServed(t, f.do("GET", "/api/nodes", nil), "nothing")
	}
	round()
	f.breakTable(t, "api_unkeyed_usage") // written last, so the others roll back
	if err := f.srv.auth.access.flush(); err == nil {
		t.Fatal("flush did not fail")
	}
	round()
	f.execDB(t, `ALTER TABLE api_unkeyed_usage_broken RENAME TO api_unkeyed_usage`)
	for range 2 { // the second has nothing to add
		f.flush(t)
	}
	if got := usageOf(t, f.st, "key"); len(got) != 1 || got[0].Requests != 2 {
		t.Errorf("key usage = %+v", got)
	}
	if got := unkeyedOf(t, f.st); len(got) != 1 || got[0].Requests != 2 {
		t.Errorf("unkeyed = %+v", got)
	}
	if got := visitorDaysOf(t, f.st); len(got) != 1 || got[0].Refused != 2 || got[0].Addresses != 1 {
		t.Errorf("visitor days = %+v", got)
	}
}

func TestUnkeyedBufferBounded(t *testing.T) {
	f := newAccessFixture(t, accessObserve)
	a := f.srv.auth.access
	r := httptest.NewRequest("GET", "/api/nodes", nil)
	for i := range 6000 {
		r.Header.Set("User-Agent", fmt.Sprint(i, strings.Repeat("x", 200)))
		a.record(accessCaller{address: "203.0.113.10"}, r, time.Now(), 2, codeKeyRequired)
	}
	if n := len(a.usage.unkeyed); n > 5000 {
		t.Errorf("%d entries", n)
	}
	for k := range a.usage.unkeyed {
		if len(k.agent) > 120 {
			t.Fatalf("user agent of %d bytes", len(k.agent))
		}
	}
	f.flush(t)
	var requests, bytes int64
	for _, u := range unkeyedOf(t, f.st) {
		requests += u.Requests
		bytes += u.Bytes
	}
	if requests != 6000 || bytes != 12000 {
		t.Errorf("%d requests, %d bytes", requests, bytes)
	}
}

func TestUsageStoredAtClose(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	expectServed(t, f.do("GET", "/api/nodes", nil, as(alice)), "account")
	f.srv.closeUserManagement()
	st, err := users.Open(f.srv.auth.set.dbPath, filepath.Join(t.TempDir(), "meshcore.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got := usageOf(t, st, "account"); len(got) != 1 || got[0].Requests != 1 {
		t.Errorf("usage = %+v", got)
	}
}

// At shutdown the usage is stored before the wait for running mails.
func TestUsageStoredBeforeTheMails(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	expectServed(t, f.do("GET", "/api/nodes", nil, as(alice)), "account")
	a := f.srv.auth
	a.auditWG.Add(1)
	a.wg.Add(1)
	mailsDone := sync.OnceFunc(func() { a.wg.Done(); a.auditWG.Done() })
	defer mailsDone()
	closed := make(chan struct{})
	go func() { f.srv.closeUserManagement(); close(closed) }()
	waitUntil(t, "the usage to be stored", func() bool { return len(usageOf(t, f.st, "account")) == 1 })
	select {
	case <-closed:
		t.Error("closed while a mail was running")
	default:
	}
	mailsDone()
	<-closed
}

func TestPruneRemovesOldAPIUsage(t *testing.T) {
	for name, f := range map[string]*authFixture{
		"enforce": newAccessFixture(t, accessEnforce),
		// Addresses stored before the operator turned apiAccess off.
		"off": newAuthFixture(t),
	} {
		t.Run(name, func(t *testing.T) {
			old, today := time.Now().UTC().AddDate(0, 0, -31).Format(time.DateOnly), time.Now().UTC().Format(time.DateOnly)
			for _, day := range []string{old, today} {
				if err := f.st.AddAPIUsage(nil, []users.APIVisitorDay{{Day: day, Refused: 1}},
					[]users.APIUnkeyed{{Day: day, Address: "203.0.113.10", UserAgent: day, Requests: 1}}); err != nil {
					t.Fatal(err)
				}
			}
			f.srv.auth.prune()
			if got := visitorDaysOf(t, f.st); len(got) != 1 || got[0].Day != today {
				t.Errorf("visitor days = %+v", got)
			}
			if got := unkeyedOf(t, f.st); len(got) != 1 || got[0].UserAgent != today {
				t.Errorf("clients without access = %+v", got)
			}
		})
	}
}

// The bytes of a response are counted without hiding the writer below.
func TestAccessCountsBytes(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	f.router = mux.NewRouter()
	f.router.Use(f.srv.accessGate)
	f.router.HandleFunc("/api/nodes", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "12345")
		w.(http.Flusher).Flush()
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		io.Copy(w, io.LimitReader(strings.NewReader("1234567"), 7))
	})
	w := f.do("GET", "/api/nodes", nil, as(alice))
	if !w.Flushed || w.Body.Len() != 12 {
		t.Errorf("flushed %v, %d bytes", w.Flushed, w.Body.Len())
	}
	f.flush(t)
	if got := usageOf(t, f.st, "account"); len(got) != 1 || got[0].Bytes != 12 {
		t.Errorf("usage = %+v", got)
	}
}

// An upgrade counts as one request and gets the original writer, which the
// upgrader hijacks.
func TestAccessUpgradeNotWrapped(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	f.srv.auth.access.set.visitor.perDay = 1
	f.fakeClock()
	var got http.ResponseWriter
	h := f.srv.accessGate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { got = w }))
	r := httptest.NewRequest("GET", "/ws", nil)
	r.RemoteAddr = "203.0.113.10:5555"
	r.Header.Set("Upgrade", "websocket")
	f.visitor()(r)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got != http.ResponseWriter(w) {
		t.Errorf("writer = %T", got)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	expectLimited(t, w, codeDailyLimit)
}

func TestAccessCountsConcurrently(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	f.srv.auth.access.set.visitor.perDay = 100
	f.fakeClock()
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	v := f.visitor()
	var wg sync.WaitGroup
	var mu sync.Mutex
	served := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				w := f.serve("GET", "/api/nodes", nil, v)
				f.serve("GET", "/api/nodes", nil, as(alice))
				if err := f.srv.auth.access.flush(); err != nil {
					t.Error(err)
				}
				if w.Code == 200 {
					mu.Lock()
					served++
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	f.flush(t)
	if served != 100 {
		t.Errorf("%d visitor requests served, want 100", served)
	}
	if got := usageOf(t, f.st, "account"); len(got) != 1 || got[0].Requests != 200 {
		t.Errorf("account usage = %+v", got)
	}
	if got := visitorDaysOf(t, f.st); len(got) != 1 || got[0].Refused != 100 || got[0].Limited != 1 {
		t.Errorf("visitor days = %+v", got)
	}
}

// A browser tab whose pass expired gets a new one in "observe", where no 401
// tells it to ask.
func TestObserveRenewsPass(t *testing.T) {
	sameOrigin := header("Sec-Fetch-Site", "same-origin")
	for _, mode := range []accessMode{accessObserve, accessEnforce} {
		f := newAccessFixture(t, mode)
		now := f.fakeClock()
		expired := f.visitor()
		*now = now.Add(25 * time.Hour)
		for _, row := range []struct {
			name          string
			mods          []reqMod
			renew, notice bool
		}{
			{"expired pass in a browser", []reqMod{expired, sameOrigin}, true, false},
			{"expired pass elsewhere", []reqMod{expired}, false, true},
			{"no pass in a browser", []reqMod{sameOrigin}, true, true},
			{"invalid pass in a browser", []reqMod{cookie(visitorCookieName, "x"), sameOrigin}, true, true},
			{"no pass", nil, false, true},
			{"valid pass", []reqMod{f.visitor(), sameOrigin}, false, false},
		} {
			w := f.do("GET", "/api/nodes", nil, row.mods...)
			observe := mode == accessObserve
			c := visitorCookie(w)
			if (c != nil) != (row.renew && observe) {
				t.Errorf("%s: %s: cookie = %v", mode, row.name, c)
			}
			if c != nil {
				if _, ok := f.srv.auth.access.passes.verify(c.Value); !ok {
					t.Errorf("%s: %s: the new pass is not valid", mode, row.name)
				}
			}
			if got := w.Header().Get("X-CoreScope-API-Notice") != ""; got != (row.notice && observe) {
				t.Errorf("%s: %s: notice = %v", mode, row.name, got)
			}
		}
		f.flush(t)
		want := []users.APIUnkeyed{
			{Address: "203.0.113.10", Requests: 3},
			{UserAgent: "expired visitor pass", Requests: 2},
		}
		if got := unkeyedOf(t, f.st); !slices.Equal(got, want) {
			t.Errorf("%s: unkeyed = %+v, want %+v", mode, got, want)
		}
		if got := visitorDaysOf(t, f.st); len(got) != 1 || got[0].Refused != 5 {
			t.Errorf("%s: visitor days = %+v", mode, got)
		}
	}
}

// With one day filling the buffer, the summing entries of the next still fit.
func TestUnkeyedBufferNextDay(t *testing.T) {
	f := newAccessFixture(t, accessObserve)
	now := f.fakeClock()
	expired := f.visitor()
	for day := range 2 {
		*now = now.Add(time.Duration(day) * 48 * time.Hour)
		for i := range 5100 {
			f.do("GET", "/api/nodes", nil, header("User-Agent", fmt.Sprint(day, "-", i)))
		}
	}
	for range 10 {
		f.do("GET", "/api/nodes", nil, expired)
	}
	f.flush(t)
	var requests int64
	for _, u := range unkeyedOf(t, f.st) {
		requests += u.Requests
	}
	if requests != 10210 {
		t.Errorf("%d requests stored, want 10210", requests)
	}
}

func TestClockStepsOverMidnight(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	f.srv.auth.access.set.visitor.perDay = 3
	now := f.fakeClock()
	midnight := *now
	v := f.visitor()
	get := func() *httptest.ResponseRecorder { return f.do("GET", "/api/nodes", nil, v) }
	expectServed(t, get(), "after midnight")
	*now = midnight.Add(-time.Second)
	expectServed(t, get(), "a step back")
	*now = midnight.Add(time.Second)
	expectServed(t, get(), "after midnight again")
	expectLimited(t, get(), codeDailyLimit)
	// A clock that was a week ahead starts the real day afresh. Not through
	// the gate: its minute limiter relies on the monotonic clock, which a fake
	// one lacks.
	d := f.srv.auth.access.visitorDay
	if ok, _ := d.take("203.0.113.10", 3, midnight.Add(-7*24*time.Hour)); !ok || d.used["203.0.113.10"] != 1 {
		t.Errorf("after the correction: %v, day count %d", ok, d.used["203.0.113.10"])
	}
}

// A request belongs to the day it started in, for the limit and the usage.
func TestUsageDayIsTheStart(t *testing.T) {
	f := newAccessFixture(t, accessEnforce)
	now := f.fakeClock()
	day := now.Format(time.DateOnly)
	*now = now.Add(24*time.Hour - time.Second)
	alice := f.registerAndActivate(t, "alice@example.org", "Alice", pw)
	f.router = mux.NewRouter()
	f.router.Use(f.srv.accessGate)
	f.router.HandleFunc("/api/nodes", func(http.ResponseWriter, *http.Request) { *now = now.Add(2 * time.Second) })
	expectServed(t, f.do("GET", "/api/nodes", nil, as(alice)), "over midnight")
	f.flush(t)
	if got := usageOf(t, f.st, "account"); len(got) != 1 || got[0].Day != day || got[0].Requests != 1 {
		t.Errorf("usage = %+v, want day %s", got, day)
	}
}
