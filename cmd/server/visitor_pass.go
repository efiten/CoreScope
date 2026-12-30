package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"net/http"
	"path"
	"strings"
	"time"
)

// The visitor pass shows that a request comes from a browser that loaded the
// site. It is a random id and an expiry, signed; it holds no personal data.
const (
	visitorCookieName = "cs_visitor"
	visitorPassTTL    = 24 * time.Hour
	visitorPassRenew  = 12 * time.Hour // pages replace an older pass

	visitorPayloadLen = 16 + 8
)

// Strict, so that no two strings decode to the same bytes.
var visitorEncoding = base64.RawURLEncoding.Strict()

var visitorPassLen = visitorEncoding.EncodedLen(visitorPayloadLen) + 1 + visitorEncoding.EncodedLen(sha256.Size)

type visitorPasses struct {
	key []byte
	now func() time.Time
}

func (p *visitorPasses) sign(payload []byte) []byte {
	m := hmac.New(sha256.New, p.key)
	m.Write(payload)
	return m.Sum(nil)
}

func (p *visitorPasses) issue() (value string, expires time.Time) {
	payload := make([]byte, visitorPayloadLen)
	rand.Read(payload[:16]) // never fails (crypto/rand)
	expires = p.now().Add(visitorPassTTL).Truncate(time.Second)
	binary.BigEndian.PutUint64(payload[16:], uint64(expires.Unix()))
	return visitorEncoding.EncodeToString(payload) + "." + visitorEncoding.EncodeToString(p.sign(payload)), expires
}

// verify reports whether value gives access.
func (p *visitorPasses) verify(value string) (expires time.Time, ok bool) {
	expires, signed := p.open(value)
	if !signed || !p.now().Before(expires) {
		return time.Time{}, false
	}
	return expires, true
}

// open returns the expiry of a pass this server signed, also when it is past.
func (p *visitorPasses) open(value string) (expires time.Time, signed bool) {
	if len(value) != visitorPassLen {
		return time.Time{}, false
	}
	body, mac, found := strings.Cut(value, ".")
	if !found {
		return time.Time{}, false
	}
	payload, err := visitorEncoding.DecodeString(body)
	if err != nil || len(payload) != visitorPayloadLen {
		return time.Time{}, false
	}
	sum, err := visitorEncoding.DecodeString(mac)
	if err != nil || !hmac.Equal(sum, p.sign(payload)) {
		return time.Time{}, false
	}
	return time.Unix(int64(binary.BigEndian.Uint64(payload[16:])), 0), true
}

func (a *authService) setVisitorCookie(w http.ResponseWriter) {
	value, _ := a.access.passes.issue()
	http.SetCookie(w, &http.Cookie{Name: visitorCookieName, Value: value, Path: "/",
		MaxAge: int(visitorPassTTL / time.Second), HttpOnly: true,
		Secure: a.set.secureCookie, SameSite: http.SameSiteLaxMode})
}

// isPageRequest reports whether r is a browser loading one of the site's pages.
func isPageRequest(r *http.Request) bool {
	if r.Method != http.MethodGet || strings.HasPrefix(r.URL.Path, "/api/") ||
		!strings.Contains(r.Header.Get("Accept"), "text/html") {
		return false
	}
	ext := path.Ext(r.URL.Path)
	return ext == "" || ext == ".html"
}

// visitorPassPages gives the visitor a pass with every page, unless the one it
// has is fresh. With apiAccess off it returns next unchanged.
func (s *Server) visitorPassPages(next http.Handler) http.Handler {
	if s.auth == nil || s.auth.access == nil {
		return next
	}
	passes := s.auth.access.passes
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isPageRequest(r) {
			var expires time.Time
			if c, err := r.Cookie(visitorCookieName); err == nil {
				expires, _ = passes.verify(c.Value)
			}
			if expires.Sub(passes.now()) <= visitorPassTTL-visitorPassRenew {
				// No shared cache may hand one visitor's pass to another.
				w.Header().Set("Cache-Control", "no-store")
				s.auth.setVisitorCookie(w)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// handleVisitorPass issues a new pass to a page that is already open. The
// limit keys on the rightmost X-Forwarded-For entry, which the client cannot
// forge behind a trusted proxy.
func (s *Server) handleVisitorPass(w http.ResponseWriter, r *http.Request) {
	a := s.auth
	if address := a.visitorAddress(r); address != "" {
		if ok, wait := a.access.mint.take(address); !ok {
			writeTooManyRequests(w, wait)
			return
		}
	}
	a.setVisitorCookie(w)
	w.WriteHeader(http.StatusNoContent)
}
