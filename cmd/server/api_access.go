package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
	"github.com/meshcore-analyzer/users"
)

// The access gate: who may read the data routes and the live feed
// (docs/specs/2026-12-30-api-access-design.md, "Who gets what").

type callerKind int

const (
	callerNone     callerKind = iota // no valid pass, login or key
	callerOpen                       // a request that is always open
	callerOperator                   // X-API-Key
	callerKey                        // API key
	callerAccount                    // logged-in user on the site
	callerVisitor                    // visitor pass
)

// accessCaller is who sent a request, as the gate saw it.
type accessCaller struct {
	kind    callerKind
	id      int64     // API key id (callerKey) or user id (callerAccount)
	address string    // callerVisitor and callerNone; "" when clients cannot be told apart
	expires time.Time // end of the session or pass; zero for the other kinds
	key     *accessKey
	slot    *feedSlot // callerKey on the live feed
	// expiredPass: a callerNone with a pass of this server that is past its end.
	expiredPass bool
}

// Refusal codes, part of the API.
const (
	codePassRequired   = "visitor_pass_required"
	codeKeyRequired    = "api_key_required"
	codeKeyInvalid     = "api_key_invalid"
	codeDailyLimit     = "daily_limit"
	codeRateLimit      = "rate_limit"
	codeFeedNotAllowed = "live_feed_not_allowed"
)

var accessRefusalText = map[string]string{
	codePassRequired:   "this page needs a new visitor pass, reload it",
	codeKeyRequired:    "this data needs an API key",
	codeKeyInvalid:     "invalid or revoked API key",
	codeDailyLimit:     "daily limit reached",
	codeFeedNotAllowed: "this API key has no access to the live feed",
	codeRateLimit:      "too many requests, slow down",
}

type accessRefusal struct {
	Error string `json:"error"`
	Code  string `json:"code"`
	Docs  string `json:"docs"`
}

// openPaths are always open. Machine callers (broker hooks, mail webhooks,
// health checks) must stay in here or in openRoute: they have no key.
var openPaths = map[string]bool{
	"/api/healthz": true, "/api/health": true, "/api/config/client": true,
	"/api/spec": true, "/api/docs": true, "/api/terms": true,
	"/api/account": true, "/api/notifications/unsubscribe": true,
	"/api/push-relay/enrollment-proof": true, "/api/visitor-pass": true,
}

// openPrefixes have their own checks.
var openPrefixes = []string{"/api/auth/", "/api/account/", "/api/admin/", "/api/mqtt-hook/"}

// openRoute reports whether r's path is open to everyone. extra is
// apiAccess.openPaths.
func openRoute(r *http.Request, extra map[string]bool) bool {
	p := r.URL.Path
	if openPaths[p] || extra[p] {
		return true
	}
	for _, prefix := range openPrefixes {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	provider, isMail := strings.CutPrefix(p, "/api/mail/")
	provider, isHook := strings.CutSuffix(provider, "/webhook")
	return isMail && isHook && provider != "" && !strings.Contains(provider, "/")
}

// wantsWebSocket is at least as broad as wsOrStatic and the upgrader, which
// also accepts "websocket" in a list of protocols.
func wantsWebSocket(r *http.Request) bool {
	for _, v := range r.Header.Values("Upgrade") {
		if strings.Contains(strings.ToLower(v), "websocket") {
			return true
		}
	}
	return false
}

// opensFeed reports whether r goes to the live feed: an upgrade that no API
// route handles. Without a matched route the header decides.
func opensFeed(r *http.Request) bool {
	if !wantsWebSocket(r) {
		return false
	}
	route := mux.CurrentRoute(r)
	if route == nil {
		return true
	}
	tpl, err := route.GetPathTemplate()
	return err != nil || !strings.HasPrefix(tpl, "/api/")
}

// deviceTokenOpens reports whether r is a repeater request with a device
// token that has a scope for it. A device token opens nothing else.
func (a *authService) deviceTokenOpens(r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/api/repeaters/") || len(bearerScopesFor(r.Method, r.URL.Path)) == 0 {
		return false
	}
	tok, ok := bearerToken(r)
	if !ok || strings.HasPrefix(tok, users.APIKeyTokenPrefix) {
		return false
	}
	_, _, code := a.bearerUser(r, tok)
	return code == 0
}

func (s *Server) operatorKeyOK(r *http.Request) bool {
	key := r.Header.Get("X-API-Key")
	return s.cfg.APIKey != "" && constantTimeEqual(key, s.cfg.APIKey) && !IsWeakAPIKey(key)
}

// classify returns who sent r and, when that gives no access, the refusal
// code. The first match decides; an API key that is not active is refused
// even when the request also has a valid cookie. It may re-issue the session
// cookie on w. Call it only with apiAccess on.
func (s *Server) classify(w http.ResponseWriter, r *http.Request) (accessCaller, string) {
	a := s.auth
	// An upgrade reaches the live feed at any path without a route of its
	// own, also below the open prefixes.
	if r.Method == http.MethodOptions ||
		!wantsWebSocket(r) && (openRoute(r, a.access.set.openPaths) || a.deviceTokenOpens(r)) {
		return accessCaller{kind: callerOpen}, ""
	}
	if s.operatorKeyOK(r) {
		return accessCaller{kind: callerOperator}, ""
	}
	if tok, ok := bearerValue(r); ok && strings.HasPrefix(tok, users.APIKeyTokenPrefix) {
		if k := a.access.keyFor(tok); k != nil {
			return accessCaller{kind: callerKey, id: k.ID, key: k}, ""
		}
		return accessCaller{address: a.callerAddress(r)}, codeKeyInvalid
	}
	if id, expires, ok := a.accessSession(w, r); ok {
		return accessCaller{kind: callerAccount, id: id, expires: expires}, ""
	}
	expiredPass := false
	if c, err := r.Cookie(visitorCookieName); err == nil {
		if expires, ok := a.access.passes.verify(c.Value); ok {
			return accessCaller{kind: callerVisitor, address: a.visitorAddress(r), expires: expires}, ""
		}
		_, expiredPass = a.access.passes.open(c.Value)
	}
	code := codeKeyRequired
	if r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		code = codePassRequired
	}
	return accessCaller{address: a.callerAddress(r), expiredPass: expiredPass}, code
}

func (a *authService) callerAddress(r *http.Request) string {
	if ip, distinct := a.ipr.clientIPRightmost(r); distinct {
		return ip.String()
	}
	return ""
}

// visitorAddress is callerAddress for a limit per visitor. It warns once when
// there is no address, because visitors are then not limited.
func (a *authService) visitorAddress(r *http.Request) string {
	address := a.callerAddress(r)
	if address == "" {
		a.warnNoClientIP()
	}
	return address
}

type accessCallerKey struct{}

// callerFrom returns the caller the gate saw; callerNone for a request it
// did not check.
func callerFrom(ctx context.Context) accessCaller {
	c, _ := ctx.Value(accessCallerKey{}).(accessCaller)
	return c
}

// accessGate checks requests under /api/ and WebSocket upgrades at any path.
// Mode "enforce" refuses those without access or over their limit; "observe"
// serves them, counts what it would refuse and renews the pass of a browser.
// With apiAccess off it returns next unchanged.
func (s *Server) accessGate(next http.Handler) http.Handler {
	if s.auth == nil || s.auth.access == nil {
		return next
	}
	a := s.auth.access
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") && !wantsWebSocket(r) {
			next.ServeHTTP(w, r)
			return
		}
		now := a.now() // one day for the limit and the usage
		c, code := s.classify(w, r)
		feed, wait := opensFeed(r), time.Duration(0)
		if code == "" && feed {
			c.slot, code, wait = a.takeFeed(c)
			if slot := c.slot; slot != nil {
				defer func() {
					if !slot.kept {
						slot.release()
					}
				}()
			}
		}
		if code == "" {
			code, wait = a.check(c, r.URL, now)
		}
		enforce := a.set.mode == accessEnforce
		if code != "" && enforce {
			a.record(c, r, now, 0, code)
			s.auth.writeAccessRefusal(w, code, wait)
			return
		}
		if feed && !enforce {
			c.expires = time.Time{} // the hub closes no socket at its end
		}
		r = r.WithContext(context.WithValue(r.Context(), accessCallerKey{}, c))
		switch {
		case c.kind == callerOpen:
			next.ServeHTTP(w, r)
			return
		case c.kind == callerNone:
			if code == codePassRequired {
				// No 401 tells the page to ask for a pass.
				s.auth.setVisitorCookie(w)
			}
			if code != codePassRequired || !c.expiredPass {
				w.Header().Set("X-CoreScope-API-Notice", s.auth.accessNotice())
			}
		}
		if feed {
			// The upgrader hijacks w, so it gets the original.
			a.record(c, r, now, 0, code)
			next.ServeHTTP(w, r)
			if enforce {
				s.recheckFeed(w, r, c)
			}
			return
		}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK, onHeader: keepFromSharedCaches}
		defer func() { a.record(c, r, now, rec.bytes, code) }()
		next.ServeHTTP(rec, r)
		rec.sendHeader()
	})
}

// recheckFeed closes the socket of c when its key or session ended after
// classify: that change did not find the socket in the hub yet.
func (s *Server) recheckFeed(w http.ResponseWriter, r *http.Request, c accessCaller) {
	a := s.auth.access
	switch c.kind {
	case callerKey:
		if !a.keepsFeed(c.key) {
			a.closeKeyFeeds()
		}
	case callerAccount:
		if _, _, ok := s.auth.accessSession(w, r); !ok {
			a.closeAccountFeeds(c.id)
		}
	}
}

// keepFromSharedCaches corrects the Cache-Control a handler set for a public
// route: a shared cache would hand out the cookie of one client, or data
// behind the gate, to others.
func keepFromSharedCaches(h http.Header) {
	if len(h.Values("Set-Cookie")) > 0 {
		h.Set("Cache-Control", "no-store")
		return
	}
	cc := h.Get("Cache-Control")
	if !strings.Contains(strings.ToLower(cc), "public") {
		return
	}
	parts := strings.Split(cc, ",")
	for i, p := range parts {
		if parts[i] = strings.TrimSpace(p); strings.EqualFold(parts[i], "public") {
			parts[i] = "private"
		}
	}
	h.Set("Cache-Control", strings.Join(parts, ", "))
}

func (a *authService) apiDocsURL() string { return a.set.baseURL.String() + "/#/api-terms" }

// accessNotice tells a client without access, in mode "observe", what is
// coming.
func (a *authService) accessNotice() string {
	from := ""
	if d := a.access.set.noticeDate; d != "" {
		from = " from " + d
	}
	return "An API key is required" + from + ", see " + a.apiDocsURL()
}

// writeAccessRefusal answers with the status of code and the body every
// refusal of the gate has. wait is only for the codes that answer 429.
func (a *authService) writeAccessRefusal(w http.ResponseWriter, code string, wait time.Duration) {
	status := http.StatusUnauthorized
	switch code {
	case codeFeedNotAllowed:
		status = http.StatusForbidden
	case codeDailyLimit, codeRateLimit:
		status = http.StatusTooManyRequests
		setRetryAfter(w, wait)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(accessRefusal{Error: accessRefusalText[code], Code: code, Docs: a.apiDocsURL()})
}

const (
	accessSessionTTL = time.Minute
	accessSessionMax = 10000
)

type cachedSession struct {
	userID         int64 // 0: no valid session
	expires, until time.Time
}

// sessionCache remembers by token hash which sessions are valid and which are
// not, so the gate does not read users.db on every request.
type sessionCache struct {
	now func() time.Time

	mu  sync.Mutex
	gen uint64 // raised by drop and forget
	m   map[string]cachedSession
}

// get returns the cached answer; userID 0 means no valid session.
func (c *sessionCache) get(hash string) (userID int64, expires time.Time, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[hash]
	if !ok || !c.now().Before(e.until) {
		return 0, time.Time{}, false
	}
	return e.userID, e.expires, true
}

// generation is read before a lookup in users.db and passed to put.
func (c *sessionCache) generation() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

// put stores the answer of a lookup at generation gen (userID 0: no valid
// session). It stores nothing when a session was dropped since: the lookup
// may predate that change.
func (c *sessionCache) put(hash string, userID int64, expires time.Time, gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return
	}
	// Starting over costs one lookup per session still in use.
	if c.m == nil || len(c.m) >= accessSessionMax {
		c.m = map[string]cachedSession{}
	}
	until := c.now().Add(accessSessionTTL)
	if userID != 0 && expires.Before(until) {
		until = expires
	}
	c.m[hash] = cachedSession{userID: userID, expires: expires, until: until}
}

// drop removes the sessions of userID, and the "no valid session" answers,
// which may be about that account.
func (c *sessionCache) drop(userID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	for h, e := range c.m {
		if e.userID == userID || e.userID == 0 {
			delete(c.m, h)
		}
	}
}

// forget removes one session.
func (c *sessionCache) forget(hash string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	delete(c.m, hash)
}

// accessSession returns the active user behind the session cookie. The lookup
// goes through cookieUser, which extends the session, and holds no lock. A
// database error is not cached.
func (a *authService) accessSession(w http.ResponseWriter, r *http.Request) (userID int64, expires time.Time, ok bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil || c.Value == "" {
		return 0, time.Time{}, false
	}
	cache, hash := &a.access.sessions, users.HashToken(c.Value)
	if userID, expires, ok = cache.get(hash); ok {
		return userID, expires, userID != 0
	}
	gen := cache.generation()
	u, sess, err := a.cookieUser(w, r)
	if err != nil {
		if errors.Is(err, users.ErrNotFound) {
			cache.put(hash, 0, time.Time{}, gen)
		}
		return 0, time.Time{}, false
	}
	cache.put(hash, u.ID, sess.ExpiresAt, gen)
	return u.ID, sess.ExpiresAt, true
}

// dropAccount forgets the cached sessions of userID and closes its live
// feed; a page that is still logged in reconnects. Call it after a session or
// the account changed in users.db. Safe on nil (apiAccess off).
func (a *apiAccess) dropAccount(userID int64) {
	if a == nil {
		return
	}
	a.sessions.drop(userID)
	a.closeAccountFeeds(userID)
}

// accountChanged applies a new account status, or its removal, to the cached
// sessions and the API keys. Safe on nil (apiAccess off).
func (a *apiAccess) accountChanged(userID int64) {
	if a == nil {
		return
	}
	a.dropAccount(userID)
	if err := a.reloadKeysWithout(func(k *accessKey) bool { return k.UserID == userID }); err != nil {
		log.Printf("[api-access] reload keys after a change to user #%d: %v", userID, err)
	}
}

// keyChanged applies a change to the API key id in users.db, or its removal,
// to the gate. Call it before answering.
func (a *apiAccess) keyChanged(id int64) {
	if err := a.reloadKeysWithout(func(k *accessKey) bool { return k.ID == id }); err != nil {
		log.Printf("[api-access] reload keys after a change to key #%d, it is refused until a reload works: %v", id, err)
	}
}
