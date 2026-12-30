package main

import (
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/meshcore-analyzer/users"
)

// accessKey is one active API key in memory.
type accessKey struct {
	users.APIKey
	minute *rateLimiter // one bucket, kept across reloads
}

// newBurstLimiter allows burst requests at once, refilled at perMinute.
func newBurstLimiter(perMinute, burst int) *rateLimiter {
	l := newRateLimiter(perMinute, time.Minute)
	l.burst = float64(burst)
	return l
}

// setLimits changes the limits and keeps what the buckets hold, up to the
// new burst.
func (l *rateLimiter) setLimits(perMinute, burst int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rate, l.burst = float64(perMinute)/60, float64(burst)
}

// minuteOnly has the requests an open tab repeats by itself, on a timer or
// when packets come in: per path, whether a query is the one the site sends
// then. Another query can cost far more, so it counts toward the day. Routes
// with packets, nodes or messages do not belong here: the daily limit is there
// for those.
var minuteOnly = map[string]func(rawQuery string, now time.Time) bool{
	"/api/stats":              queryIs(""),
	"/api/packets/timestamps": sinceInTimeline,
	// Observers page
	"/api/mqtt/status":               queryIs(""),
	"/api/observers":                 queryIs(""),
	"/api/observers/clock-skew":      queryIs(""),
	"/api/observers/metrics/summary": queryIs("window=1h"),
	// Analytics: the Scopes and Roles tabs
	"/api/scope-stats":     queryIs("window=1h", "window=24h", "window=7d"),
	"/api/analytics/roles": queryIs(""),
	// Map: the ducting layer
	"/api/ducting": queryIs(""),
	// Performance page
	"/api/perf":               queryIs(""),
	"/api/perf/io":            queryIs(""),
	"/api/perf/sqlite":        queryIs(""),
	"/api/perf/write-sources": queryIs(""),
}

func queryIs(allowed ...string) func(string, time.Time) bool {
	return func(rawQuery string, _ time.Time) bool { return slices.Contains(allowed, rawQuery) }
}

// timelineMax is the longest timeline of the live page (data-scope in
// live.js), and some room for a browser clock that is behind.
const timelineMax = 24*time.Hour + 5*time.Minute

// sinceInTimeline accepts only the format of toISOString: the handler compares
// since as text, so another zone could reach further back than it says.
func sinceInTimeline(rawQuery string, now time.Time) bool {
	value, ok := strings.CutPrefix(rawQuery, "since=")
	if !ok || len(value) > 64 {
		return false
	}
	value, err := url.QueryUnescape(value)
	if err != nil {
		return false
	}
	since, err := time.Parse("2006-01-02T15:04:05.000Z", value)
	return err == nil && now.Sub(since) <= timelineMax
}

// countsTowardDay reports whether a request of c for u at now uses up its day.
func countsTowardDay(c accessCaller, u *url.URL, now time.Time) bool {
	if c.kind == callerKey {
		return true
	}
	polled := minuteOnly[u.Path]
	return polled == nil || !polled(u.RawQuery, now)
}

// check applies the limits of c and counts the request, which came in at
// now, when it fits. It returns the refusal code, "" when there is room, and
// how long to wait.
func (a *apiAccess) check(c accessCaller, u *url.URL, now time.Time) (code string, wait time.Duration) {
	var (
		day            *dayCounter
		minute         *rateLimiter
		who, minuteKey string
		perDay         int
	)
	switch c.kind {
	case callerVisitor:
		if c.address == "" {
			return "", 0
		}
		day, minute, perDay = a.visitorDay, a.visitorMinute, a.set.visitor.perDay
		who, minuteKey = c.address, c.address
	case callerAccount:
		day, minute, perDay = a.accountDay, a.accountMinute, a.set.account.perDay
		who = strconv.FormatInt(c.id, 10)
		minuteKey = who
	case callerKey:
		day, minute, perDay = a.keyDay, c.key.minute, c.key.PerDay
		who = strconv.FormatInt(c.id, 10)
	default:
		return "", 0
	}
	counts := countsTowardDay(c, u, now)
	if counts {
		if ok, reset := day.room(who, perDay, now); !ok {
			return codeDailyLimit, reset
		}
	}
	if ok, wait := minute.take(minuteKey); !ok {
		return codeRateLimit, wait
	}
	if counts {
		// Another request may have used the last room since.
		if ok, reset := day.take(who, perDay, now); !ok {
			return codeDailyLimit, reset
		}
	}
	return "", 0
}

// reloadKeys replaces the in-memory keys with the active ones in users.db.
// On an error the previous keys stay: after a change that ends or replaces
// keys, use reloadKeysWithout.
func (a *apiAccess) reloadKeys() error {
	return a.reloadKeysWithout(func(*accessKey) bool { return false })
}

// reloadKeysWithout is reloadKeys after a change to the keys that match, by
// owner or by key id: when the read fails, those are dropped and the others
// stay, and tick tries again. It closes the live feed of keys that lost it.
func (a *apiAccess) reloadKeysWithout(changed func(*accessKey) bool) error {
	err := a.swapKeys(changed)
	a.closeKeyFeeds()
	return err
}

// swapKeys does the reload. The mutex spans the read and the swap, so an
// older read never replaces a newer one.
func (a *apiAccess) swapKeys(changed func(*accessKey) bool) error {
	a.keysMu.Lock()
	defer a.keysMu.Unlock()
	var old map[string]*accessKey
	if p := a.keys.Load(); p != nil {
		old = *p
	}
	list, err := a.st.ActiveAPIKeys()
	a.keysStale.Store(err != nil)
	if err != nil {
		if old != nil {
			kept := maps.Clone(old)
			maps.DeleteFunc(kept, func(_ string, k *accessKey) bool { return changed(k) })
			a.keys.Store(&kept)
		}
		return err
	}
	minutes := make(map[int64]*rateLimiter, len(old))
	for _, k := range old {
		minutes[k.ID] = k.minute
	}
	keys := make(map[string]*accessKey, len(list))
	for _, k := range list {
		minute := minutes[k.ID]
		if minute == nil {
			minute = newBurstLimiter(k.PerMinute, k.Burst)
			minute.now = func() time.Time { return a.now() }
		} else {
			minute.setLimits(k.PerMinute, k.Burst)
		}
		keys[k.TokenHash] = &accessKey{APIKey: k, minute: minute}
	}
	a.keys.Store(&keys)
	return nil
}

// keyFor returns the active key of a raw token, or nil.
func (a *apiAccess) keyFor(raw string) *accessKey {
	keys := a.keys.Load()
	if keys == nil {
		return nil
	}
	return (*keys)[users.HashToken(raw)]
}

// maxKeyFeeds is how many live feed connections one key may hold.
const maxKeyFeeds = 2

// feedRetryAfter is the wait for a key with all its connections in use. The
// server drops a dead one within this time.
const feedRetryAfter = time.Minute

// feedSlot is one live feed connection of a key.
type feedSlot struct {
	kept    bool   // a socket has it and releases it; set while the gate waits
	release func() // may be called more than once
}

// takeFeed reserves a live feed connection for c. A caller that is not a key
// needs none. It returns the refusal code, "" when there is room.
func (a *apiAccess) takeFeed(c accessCaller) (slot *feedSlot, code string, wait time.Duration) {
	if c.kind != callerKey {
		return nil, "", 0
	}
	if !c.key.LiveFeed {
		return nil, codeFeedNotAllowed, 0
	}
	a.feedsMu.Lock()
	defer a.feedsMu.Unlock()
	if a.feeds[c.id] >= maxKeyFeeds {
		return nil, codeRateLimit, feedRetryAfter
	}
	a.feeds[c.id]++
	return &feedSlot{release: sync.OnceFunc(func() {
		a.feedsMu.Lock()
		defer a.feedsMu.Unlock()
		if a.feeds[c.id]--; a.feeds[c.id] == 0 {
			delete(a.feeds, c.id)
		}
	})}, "", 0
}

// closeFeeds closes the sockets that match. In mode "observe" they stay. Call
// it with no lock held.
func (a *apiAccess) closeFeeds(match func(accessCaller) bool) {
	if a.set.mode == accessEnforce {
		a.hub.CloseCallers(match)
	}
}

// keepsFeed reports whether the token of k still gives the live feed.
func (a *apiAccess) keepsFeed(k *accessKey) bool {
	keys := a.keys.Load()
	if keys == nil {
		return false
	}
	now := (*keys)[k.TokenHash]
	return now != nil && now.LiveFeed
}

func (a *apiAccess) closeKeyFeeds() {
	a.closeFeeds(func(c accessCaller) bool { return c.kind == callerKey && !a.keepsFeed(c.key) })
}

func (a *apiAccess) closeAccountFeeds(userID int64) {
	a.closeFeeds(func(c accessCaller) bool { return c.kind == callerAccount && c.id == userID })
}
