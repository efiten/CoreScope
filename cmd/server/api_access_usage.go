package main

import (
	"fmt"
	"log"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/meshcore-analyzer/users"
)

// What the access gate counts (docs/specs/2026-12-30-api-access-design.md,
// "Data and performance"). Requests add to memory, flush writes to users.db.

// accessFlushEvery is a variable for the tests.
var accessFlushEvery = time.Minute

const (
	dayCounterMax = 100000
	// Entries usageBuffer holds between two flushes.
	maxUsageOwners  = 100000
	maxUsageDays    = 30
	maxUsageUnkeyed = 5000

	maxUnkeyedAgent = 120
)

const daySeconds = 24 * 60 * 60

// clockStepMax is how far the clock may step back over midnight. A bigger
// step means it was wrong before.
const clockStepMax = time.Hour

func utcDay(t time.Time) int64 { return t.Unix() / daySeconds }

func dayString(day int64) string { return time.Unix(day*daySeconds, 0).UTC().Format(time.DateOnly) }

// dayCounter counts requests per key in the current UTC day.
type dayCounter struct {
	what string // for the warning

	mu       sync.Mutex
	day      int64
	used     map[string]int
	limited  int64      // keys that reached their limit
	ended    *dayTotals // the last day before this one that had requests
	warnFull sync.Once
}

type dayTotals struct {
	day           int64
	keys, limited int64
}

func newDayCounter(what string) *dayCounter {
	return &dayCounter{what: what, used: map[string]int{}}
}

// take counts one request of key at now. At the limit it counts nothing and
// reports how long until the next day.
func (d *dayCounter) take(key string, limit int, now time.Time) (ok bool, reset time.Duration) {
	return d.use(key, limit, now, true)
}

// room is take without counting.
func (d *dayCounter) room(key string, limit int, now time.Time) (ok bool, reset time.Duration) {
	return d.use(key, limit, now, false)
}

func (d *dayCounter) use(key string, limit int, now time.Time, count bool) (ok bool, reset time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rollLocked(now)
	n, known := d.used[key]
	if n >= limit {
		return false, time.Unix((d.day+1)*daySeconds, 0).Sub(now)
	}
	if !count {
		return true, 0
	}
	if !known && len(d.used) >= dayCounterMax {
		d.warnFull.Do(func() {
			log.Printf("[api-access] %d %s counted today, more are served without a daily limit", dayCounterMax, d.what)
		})
		return true, 0
	}
	d.used[key] = n + 1
	if n+1 == limit {
		d.limited++
	}
	return true, 0
}

// restore sets the count of key for the day of now.
func (d *dayCounter) restore(key string, n int, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rollLocked(now)
	d.used[key] = n
}

// totals returns the day that ended last and the current one, without days
// that had no requests.
func (d *dayCounter) totals(now time.Time) []dayTotals {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rollLocked(now)
	var out []dayTotals
	if d.ended != nil {
		out = append(out, *d.ended)
	}
	if len(d.used) > 0 {
		out = append(out, d.currentLocked())
	}
	return out
}

func (d *dayCounter) currentLocked() dayTotals {
	return dayTotals{day: d.day, keys: int64(len(d.used)), limited: d.limited}
}

// rollLocked starts a new day. Just before the current one it does nothing:
// the clock stepped back, or the request came in before midnight.
func (d *dayCounter) rollLocked(now time.Time) {
	day := utcDay(now)
	if day == d.day || day < d.day && utcDay(now.Add(clockStepMax)) >= d.day {
		return
	}
	if len(d.used) > 0 {
		t := d.currentLocked()
		d.ended = &t
	}
	d.day, d.used, d.limited = day, map[string]int{}, 0
}

type usageCounts struct{ requests, bytes, refused int64 }

type usageOwner struct {
	kind string // "key" or "account"
	id   int64
	day  string
}

type unkeyedClient struct{ day, address, agent string }

func (k unkeyedClient) sums() bool { return users.UnkeyedSum(k.address, k.agent) }

// usageBuffer holds what was counted since the last flush.
type usageBuffer struct {
	mu      sync.Mutex
	owners  map[usageOwner]usageCounts
	unkeyed map[unkeyedClient]usageCounts
	// refused has the refusals per day of visitors and of clients without access.
	refused map[string]usageCounts

	warnFull sync.Once
}

// addCounts adds c to m[k]. It returns false when k is new and m has limit
// entries.
func addCounts[K comparable](m *map[K]usageCounts, k K, c usageCounts, limit int) bool {
	old, known := (*m)[k]
	if !known && len(*m) >= limit {
		return false
	}
	if *m == nil {
		*m = map[K]usageCounts{}
	}
	(*m)[k] = usageCounts{old.requests + c.requests, old.bytes + c.bytes, old.refused + c.refused}
	return true
}

func (u *usageBuffer) addOwnerLocked(k usageOwner, c usageCounts) {
	if !addCounts(&u.owners, k, c, maxUsageOwners) {
		u.warnFull.Do(func() { log.Printf("[api-access] usage buffer full, some usage is not counted") })
	}
}

// addUnkeyedLocked sums further clients in one entry per day when full. The
// summing entries, two per day, always fit.
func (u *usageBuffer) addUnkeyedLocked(k unkeyedClient, c usageCounts) {
	if !k.sums() {
		if addCounts(&u.unkeyed, k, c, maxUsageUnkeyed-2) {
			return
		}
		k = unkeyedClient{day: k.day, agent: users.UnkeyedOther}
	}
	addCounts(&u.unkeyed, k, c, math.MaxInt)
}

func (u *usageBuffer) addRefusedLocked(day string, c usageCounts) {
	addCounts(&u.refused, day, c, maxUsageDays)
}

// takeAll empties the buffer and returns its content as rows.
func (u *usageBuffer) takeAll() (owners []users.APIUsageDelta, refused []users.APIVisitorDay, unkeyed []users.APIUnkeyed) {
	u.mu.Lock()
	o, r, k := u.owners, u.refused, u.unkeyed
	u.owners, u.refused, u.unkeyed = nil, nil, nil
	u.mu.Unlock()
	for w, c := range o {
		owners = append(owners, users.APIUsageDelta{Kind: w.kind, OwnerID: w.id, Day: w.day,
			Requests: c.requests, Bytes: c.bytes, Refused: c.refused})
	}
	for day, c := range r {
		refused = append(refused, users.APIVisitorDay{Day: day, Refused: c.refused})
	}
	for w, c := range k {
		unkeyed = append(unkeyed, users.APIUnkeyed{Day: w.day, Address: w.address, UserAgent: w.agent,
			Requests: c.requests, Bytes: c.bytes})
	}
	return owners, refused, unkeyed
}

// putBack returns the rows of takeAll to the buffer.
func (u *usageBuffer) putBack(owners []users.APIUsageDelta, refused []users.APIVisitorDay, unkeyed []users.APIUnkeyed) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, d := range owners {
		u.addOwnerLocked(usageOwner{d.Kind, d.OwnerID, d.Day}, usageCounts{d.Requests, d.Bytes, d.Refused})
	}
	for _, d := range refused {
		u.addRefusedLocked(d.Day, usageCounts{refused: d.Refused})
	}
	for _, d := range unkeyed {
		u.addUnkeyedLocked(unkeyedClient{d.Day, d.Address, d.UserAgent}, usageCounts{requests: d.Requests, bytes: d.Bytes})
	}
}

// record counts a request that came in at now, after check: code is the
// refusal, real or in mode "observe" only noted, and bytes the size of the
// response before compression. The requests of a key or account are those that count toward
// its day.
func (a *apiAccess) record(c accessCaller, r *http.Request, now time.Time, bytes int64, code string) {
	n := usageCounts{bytes: bytes}
	if code != "" {
		n.refused = 1
	}
	day := dayString(utcDay(now))
	switch c.kind {
	case callerKey, callerAccount:
		if code == "" && countsTowardDay(c, r.URL, now) {
			n.requests = 1
		}
		k := usageOwner{kind: "account", id: c.id, day: day}
		if c.kind == callerKey {
			k.kind = "key"
		}
		a.usage.mu.Lock()
		a.usage.addOwnerLocked(k, n)
		a.usage.mu.Unlock()
	case callerVisitor:
		if code == "" {
			return // visitorDay has the addresses
		}
		a.usage.mu.Lock()
		a.usage.addRefusedLocked(day, n)
		a.usage.mu.Unlock()
	case callerNone:
		n.requests = 1
		k := unkeyedClient{day: day, agent: users.UnkeyedExpiredPass}
		if !c.expiredPass { // else a tab that was left open, not a client to look up
			k.address, k.agent = c.address, users.CleanText(r.UserAgent(), maxUnkeyedAgent)
		}
		a.usage.mu.Lock()
		a.usage.addUnkeyedLocked(k, n)
		a.usage.addRefusedLocked(day, n)
		a.usage.mu.Unlock()
	}
}

// flush writes what was counted to users.db. After an error the counts are
// back in the buffer.
func (a *apiAccess) flush() error {
	a.flushMu.Lock()
	defer a.flushMu.Unlock()
	owners, refused, unkeyed := a.usage.takeAll()
	totals := a.visitorDay.totals(a.now())
	days := refused
	if !slices.Equal(totals, a.flushedTotals) {
		for _, t := range totals {
			days = append(days, users.APIVisitorDay{Day: dayString(t.day), Addresses: t.keys, Limited: t.limited})
		}
	}
	if len(owners)+len(days)+len(unkeyed) == 0 {
		return nil
	}
	if err := a.st.AddAPIUsage(owners, days, unkeyed); err != nil {
		a.usage.putBack(owners, refused, unkeyed)
		return fmt.Errorf("store usage: %w", err)
	}
	a.flushedTotals = totals
	return nil
}

// start loads the keys and what they used today. Visitors and accounts start
// the day again.
func (a *apiAccess) start() error {
	if err := a.reloadKeys(); err != nil {
		return err
	}
	now := a.now()
	today := dayString(utcDay(now))
	list, err := a.st.APIUsageSince("key", today)
	if err != nil {
		return err
	}
	for _, d := range list {
		if d.Day == today {
			a.keyDay.restore(strconv.FormatInt(d.OwnerID, 10), int(d.Requests), now)
		}
	}
	return nil
}

// loop runs tick until stop is closed. The last flush is up to the caller.
func (a *apiAccess) loop(stop <-chan struct{}) {
	t := time.NewTicker(accessFlushEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			a.tick()
		}
	}
}

// tick stores the usage and repeats a key reload that failed.
func (a *apiAccess) tick() {
	if a.keysStale.Load() {
		if err := a.reloadKeys(); err != nil {
			log.Printf("[api-access] reload keys: %v", err)
		}
	}
	if err := a.flush(); err != nil {
		log.Printf("[api-access] %v", err)
	}
}
