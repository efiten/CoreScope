package main

import (
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/meshcore-analyzer/users"
)

func TestResolveAPIAccess(t *testing.T) {
	read := func(p string) ([]byte, error) {
		switch p {
		case "terms.md":
			return []byte("Terms text"), nil
		case "empty.md":
			return []byte(" \n"), nil
		}
		return nil, errors.New("no such file")
	}
	on := func(mod func(c *APIAccessConfig)) *APIAccessConfig {
		c := &APIAccessConfig{Mode: "observe", TermsFile: "terms.md"}
		if mod != nil {
			mod(c)
		}
		return c
	}
	for _, tc := range []struct {
		name     string
		cfg      *APIAccessConfig
		userMgmt bool
		wantErr  bool
		wantNil  bool
	}{
		{name: "absent", wantNil: true},
		{name: "empty mode", cfg: &APIAccessConfig{}, wantNil: true},
		{name: "off", cfg: &APIAccessConfig{Mode: "off"}, wantNil: true},
		{name: "unknown mode", cfg: on(func(c *APIAccessConfig) { c.Mode = "on" }), userMgmt: true, wantErr: true},
		{name: "observe without user management", cfg: on(nil), wantErr: true},
		{name: "enforce without user management", cfg: on(func(c *APIAccessConfig) { c.Mode = "enforce" }), wantErr: true},
		{name: "no terms file", cfg: on(func(c *APIAccessConfig) { c.TermsFile = "" }), userMgmt: true, wantErr: true},
		{name: "missing terms file", cfg: on(func(c *APIAccessConfig) { c.TermsFile = "nope.md" }), userMgmt: true, wantErr: true},
		{name: "empty terms file", cfg: on(func(c *APIAccessConfig) { c.TermsFile = "empty.md" }), userMgmt: true, wantErr: true},
		{name: "open path outside api", cfg: on(func(c *APIAccessConfig) { c.OpenPaths = []string{"/metrics"} }), userMgmt: true, wantErr: true},
		{name: "bad notice date", cfg: on(func(c *APIAccessConfig) { c.NoticeDate = "1-2-2027" }), userMgmt: true, wantErr: true},
		{name: "impossible notice date", cfg: on(func(c *APIAccessConfig) { c.NoticeDate = "2027-02-30" }), userMgmt: true, wantErr: true},
		{name: "negative limit", cfg: on(func(c *APIAccessConfig) { c.Visitor = &APIAccessVisitorLimits{PerDay: -1} }), userMgmt: true, wantErr: true},
		{name: "valid", cfg: on(nil), userMgmt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, err := resolveAPIAccess(tc.cfg, tc.userMgmt, read)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if want := tc.wantNil || tc.wantErr; (set == nil) != want {
				t.Fatalf("set = %+v, want nil %v", set, want)
			}
		})
	}

	set, err := resolveAPIAccess(on(nil), true, read)
	if err != nil {
		t.Fatal(err)
	}
	if set.mode != accessObserve || set.terms != "Terms text" || len(set.termsHash) != 64 {
		t.Errorf("mode/terms = %q %q %q", set.mode, set.terms, set.termsHash)
	}
	if set.visitor != (accessLimits{perDay: 1000, perMinute: 120, burst: 240}) {
		t.Errorf("visitor defaults = %+v", set.visitor)
	}
	if set.account != (accessLimits{perDay: 20000, perMinute: 300, burst: 300}) {
		t.Errorf("account defaults = %+v", set.account)
	}

	set, err = resolveAPIAccess(on(func(c *APIAccessConfig) {
		c.Mode, c.NoticeDate, c.OpenPaths = "enforce", "2027-03-01", []string{"/api/healthz"}
		c.Visitor = &APIAccessVisitorLimits{PerDay: 5}
		c.Account = &APIAccessAccountLimits{PerMinute: 7}
	}), true, read)
	if err != nil {
		t.Fatal(err)
	}
	if set.mode != accessEnforce || set.noticeDate != "2027-03-01" || !set.openPaths["/api/healthz"] {
		t.Errorf("set = %+v", set)
	}
	if set.visitor != (accessLimits{perDay: 5, perMinute: 120, burst: 240}) {
		t.Errorf("visitor = %+v", set.visitor)
	}
	if set.account != (accessLimits{perDay: 20000, perMinute: 7, burst: 7}) {
		t.Errorf("account = %+v", set.account)
	}
}

func TestInitAPIAccess(t *testing.T) {
	s := &Server{cfg: &Config{APIAccess: &APIAccessConfig{Mode: "enforce"}}}
	if err := s.initUserManagement(""); err == nil || !strings.Contains(err.Error(), "userManagement.enabled") {
		t.Fatalf("enforce without userManagement: %v", err)
	}

	dir := t.TempDir()
	terms := filepath.Join(dir, "terms.md")
	if err := os.WriteFile(terms, []byte("Terms"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{
		UserManagement: &UserManagementConfig{
			Enabled: true, DBPath: filepath.Join(dir, "users.db"),
			AdminEmails: []string{"admin@example.org"}, PublicBaseURL: testBase,
			Mail:   UserMailConfig{Provider: "brevo", BrevoAPIKey: "x", FromEmail: "noreply@example.org"},
			Backup: &UsersBackupConfig{Enabled: new(bool)},
		},
		APIAccess: &APIAccessConfig{Mode: "observe", TermsFile: terms},
	}
	start := func() *Server {
		s := &Server{cfg: cfg, perfStats: NewPerfStats(), hub: NewHub()}
		if err := s.initUserManagement(filepath.Join(dir, "meshcore.db")); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s = start()
	if s.auth.access.hub != s.hub {
		t.Error("the gate does not know the hub")
	}
	value, _ := s.auth.access.passes.issue()
	st := s.auth.st
	pat, err := st.CreatePending("pat@example.org", "Pat", "x")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Activate(pat.ID, users.RoleUser, nil); err != nil {
		t.Fatal(err)
	}
	raw, k := (&authFixture{srv: s, st: st}).apiKey(t, pat.ID)
	s.closeUserManagement()

	defer func(was time.Duration) { accessFlushEvery = was }(accessFlushEvery)
	accessFlushEvery = 5 * time.Millisecond
	s = start()
	defer s.closeUserManagement()
	a := s.auth.access
	// The secret is stored, so a pass outlives a restart.
	if _, ok := a.passes.verify(value); !ok {
		t.Fatal("pass from before the restart is rejected")
	}
	if got := a.keyFor(raw); got == nil || got.ID != k.ID {
		t.Fatalf("the key is not loaded at startup: %+v", got)
	}
	a.record(accessCaller{kind: callerKey, id: k.ID}, httptest.NewRequest("GET", "/api/nodes", nil), time.Now(), 5, "")
	waitUntil(t, "the usage loop to store a request", func() bool { return len(usageOf(t, s.auth.st, "key")) == 1 })
}
