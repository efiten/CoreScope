package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/meshcore-analyzer/users"
)

// APIAccessConfig is the "apiAccess" block of config.json
// (docs/specs/2026-12-30-api-access-design.md). Absent or mode "off" means off.
type APIAccessConfig struct {
	Mode       string                  `json:"mode,omitempty"`
	NoticeDate string                  `json:"noticeDate,omitempty"`
	TermsFile  string                  `json:"termsFile,omitempty"`
	OpenPaths  []string                `json:"openPaths,omitempty"`
	Visitor    *APIAccessVisitorLimits `json:"visitor,omitempty"`
	Account    *APIAccessAccountLimits `json:"account,omitempty"`
}

type APIAccessVisitorLimits struct {
	PerDay    int `json:"perDay,omitempty"`
	PerMinute int `json:"perMinute,omitempty"`
	Burst     int `json:"burst,omitempty"`
}

// APIAccessAccountLimits has no burst: it equals perMinute.
type APIAccessAccountLimits struct {
	PerDay    int `json:"perDay,omitempty"`
	PerMinute int `json:"perMinute,omitempty"`
}

type accessMode string

const (
	accessOff     accessMode = "off"
	accessObserve accessMode = "observe"
	accessEnforce accessMode = "enforce"
)

type accessLimits struct{ perDay, perMinute, burst int }

// apiAccessSettings is the resolved form; nil means off.
type apiAccessSettings struct {
	mode             accessMode
	noticeDate       string
	terms, termsHash string
	openPaths        map[string]bool
	visitor, account accessLimits
}

// apiAccess is the running state, nil on authService when off.
type apiAccess struct {
	st     *users.Store
	set    *apiAccessSettings
	passes *visitorPasses
	mint   *rateLimiter // POST /api/visitor-pass, per address

	keyRequests *rateLimiter // new API key requests, per user

	now func() time.Time // the clock of all parts

	keysMu    sync.Mutex                            // serialises reloadKeys
	keys      atomic.Pointer[map[string]*accessKey] // by token hash
	keysStale atomic.Bool                           // the last reload failed
	sessions  sessionCache

	// Limits: visitors by address, accounts and keys by id. The per-minute
	// limit of a key is in its accessKey.
	visitorDay, accountDay, keyDay *dayCounter
	visitorMinute, accountMinute   *rateLimiter

	hub     *Hub // the live feed; nil in tests without one
	feedsMu sync.Mutex
	feeds   map[int64]int // live feed connections per key id

	usage         usageBuffer
	flushMu       sync.Mutex // serialises flush
	flushedTotals []dayTotals
}

// newAPIAccess has no API keys yet; start loads them.
func newAPIAccess(st *users.Store, set *apiAccessSettings, passKey []byte) *apiAccess {
	a := &apiAccess{st: st, set: set, now: time.Now, mint: newRateLimiter(30, time.Hour),
		keyRequests: newRateLimiter(maxAPIKeyRequests, apiKeyRequestRefill), feeds: map[int64]int{}}
	clock := func() time.Time { return a.now() }
	a.passes = &visitorPasses{key: passKey, now: clock}
	a.sessions.now = clock
	a.visitorDay = newDayCounter("visitor addresses")
	a.accountDay = newDayCounter("accounts")
	a.keyDay = newDayCounter("API keys")
	a.visitorMinute = newBurstLimiter(set.visitor.perMinute, set.visitor.burst)
	a.accountMinute = newBurstLimiter(set.account.perMinute, set.account.burst)
	a.mint.now, a.keyRequests.now, a.visitorMinute.now, a.accountMinute.now = clock, clock, clock, clock
	return a
}

// resolveAPIAccess validates the block and fills in defaults; nil when off.
func resolveAPIAccess(c *APIAccessConfig, userMgmtOn bool, readFile func(string) ([]byte, error)) (*apiAccessSettings, error) {
	if c == nil {
		return nil, nil
	}
	mode := accessMode(c.Mode)
	switch mode {
	case "", accessOff:
		return nil, nil
	case accessObserve, accessEnforce:
	default:
		return nil, fmt.Errorf("apiAccess.mode %q: use off, observe or enforce", c.Mode)
	}
	if !userMgmtOn {
		return nil, fmt.Errorf("apiAccess.mode %q needs userManagement.enabled", c.Mode)
	}
	if c.NoticeDate != "" {
		if _, err := time.Parse(time.DateOnly, c.NoticeDate); err != nil {
			return nil, fmt.Errorf("apiAccess.noticeDate %q is not YYYY-MM-DD", c.NoticeDate)
		}
	}
	if c.TermsFile == "" {
		return nil, errors.New("apiAccess.termsFile is required when mode is not off")
	}
	terms, err := readFile(c.TermsFile)
	if err != nil {
		return nil, fmt.Errorf("apiAccess.termsFile: %w", err)
	}
	if strings.TrimSpace(string(terms)) == "" {
		return nil, fmt.Errorf("apiAccess.termsFile %s is empty", c.TermsFile)
	}
	sum := sha256.Sum256(terms)
	set := &apiAccessSettings{
		mode: mode, noticeDate: c.NoticeDate,
		terms: string(terms), termsHash: hex.EncodeToString(sum[:]),
		openPaths: map[string]bool{},
	}
	for _, p := range c.OpenPaths {
		if !strings.HasPrefix(p, "/api/") {
			return nil, fmt.Errorf("apiAccess.openPaths %q does not start with /api/", p)
		}
		set.openPaths[p] = true
	}
	var v APIAccessVisitorLimits
	if c.Visitor != nil {
		v = *c.Visitor
	}
	var a APIAccessAccountLimits
	if c.Account != nil {
		a = *c.Account
	}
	if slices.Min([]int{v.PerDay, v.PerMinute, v.Burst, a.PerDay, a.PerMinute}) < 0 {
		return nil, errors.New("apiAccess: limits cannot be negative")
	}
	def := func(n, d int) int {
		if n == 0 {
			return d
		}
		return n
	}
	set.visitor = accessLimits{perDay: def(v.PerDay, 1000), perMinute: def(v.PerMinute, 120), burst: def(v.Burst, 240)}
	perMinute := def(a.PerMinute, 300)
	set.account = accessLimits{perDay: def(a.PerDay, 20000), perMinute: perMinute, burst: perMinute}
	return set, nil
}
