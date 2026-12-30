package users

import (
	"errors"
	"strings"
	"testing"
)

var testLimits = APIKeyLimits{PerDay: 1000, PerMinute: 10, Burst: 20}

func testKeyRequest() APIKeyRequest {
	return APIKeyRequest{Name: "map", URL: "https://example.org", Purpose: "show nodes", ExpectedPerDay: 100, TermsHash: "th"}
}

func mustActiveUser(t *testing.T, st *Store, email string) *User {
	t.Helper()
	u := mustCreate(t, st, email, "Pat")
	if err := st.Activate(u.ID, RoleUser, nil); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	return u
}

func mustRequestKey(t *testing.T, st *Store, userID int64) *APIKey {
	t.Helper()
	k, err := st.RequestAPIKey(userID, testKeyRequest())
	if err != nil {
		t.Fatalf("RequestAPIKey: %v", err)
	}
	return k
}

func mustApproveKey(t *testing.T, st *Store, id, reviewer int64) *APIKey {
	t.Helper()
	k, err := st.ApproveAPIKey(id, reviewer, testLimits, "")
	if err != nil {
		t.Fatalf("ApproveAPIKey: %v", err)
	}
	return k
}

func activeKeys(t *testing.T, st *Store) []APIKey {
	t.Helper()
	keys, err := st.ActiveAPIKeys()
	if err != nil {
		t.Fatalf("ActiveAPIKeys: %v", err)
	}
	return keys
}

func TestAPIKeyLifecycle(t *testing.T) {
	st, clk := newTestStore(t)
	u := mustActiveUser(t, st, "pat@example.org")
	admin := mustActiveUser(t, st, "ada@example.org")

	k := mustRequestKey(t, st, u.ID)
	if k.ID == 0 || k.UserID != u.ID || k.Status != APIKeyPending || k.APIKeyRequest != testKeyRequest() ||
		k.APIKeyLimits != (APIKeyLimits{}) || k.TokenHash != "" || k.Prefix != "" || k.DecidedAt != nil ||
		k.ReviewerID != nil || !k.CreatedAt.Equal(clk.Now()) || !k.TermsAt.Equal(clk.Now()) {
		t.Fatalf("new key: %+v", k)
	}
	if _, _, err := st.IssueAPIKeyToken(u.ID, k.ID); !errors.Is(err, ErrAPIKeyTransition) {
		t.Fatalf("token before approval: %v", err)
	}

	limits := APIKeyLimits{PerDay: 5, PerMinute: 2, Burst: 3, LiveFeed: true}
	k, err := st.ApproveAPIKey(k.ID, admin.ID, limits, "  credit the source  ")
	if err != nil {
		t.Fatal(err)
	}
	if k.Status != APIKeyApproved || k.APIKeyLimits != limits || k.Note != "credit the source" ||
		k.ReviewerID == nil || *k.ReviewerID != admin.ID || k.DecidedAt == nil || !k.DecidedAt.Equal(clk.Now()) {
		t.Fatalf("approved key: %+v", k)
	}
	if got := activeKeys(t, st); len(got) != 0 {
		t.Fatalf("approved key without a token is active: %+v", got)
	}

	raw, k, err := st.IssueAPIKeyToken(u.ID, k.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(raw, "csk_") || k.TokenHash != HashToken(raw) || k.Prefix != raw[:12] {
		t.Fatalf("token %q, key %+v", raw, k)
	}
	if got := activeKeys(t, st); len(got) != 1 || got[0].ID != k.ID || got[0].TokenHash != HashToken(raw) {
		t.Fatalf("active keys: %+v", got)
	}
	raw2, k2, err := st.IssueAPIKeyToken(u.ID, k.ID)
	if err != nil {
		t.Fatal(err)
	}
	if raw2 == raw || k2.TokenHash == k.TokenHash || k2.TokenHash != HashToken(raw2) {
		t.Fatalf("second issue kept the token: %+v", k2)
	}

	k3, err := st.RevokeAPIKey(k.ID, admin.ID, "abuse")
	if err != nil {
		t.Fatal(err)
	}
	if k3.Status != APIKeyRevoked || k3.TokenHash != "" || k3.Note != "abuse" {
		t.Fatalf("revoked key: %+v", k3)
	}
	if got := activeKeys(t, st); len(got) != 0 {
		t.Fatalf("revoked key is active: %+v", got)
	}
	all, err := st.AllAPIKeys()
	if err != nil || len(all) != 1 || all[0].Status != APIKeyRevoked {
		t.Fatalf("revoked row not kept: %+v, %v", all, err)
	}
}

func TestAPIKeyTransitions(t *testing.T) {
	st, _ := newTestStore(t)
	admin := mustActiveUser(t, st, "ada@example.org")
	ops := []struct {
		name    string
		allowed APIKeyStatus
		do      func(id int64) (*APIKey, error)
	}{
		{"approve", APIKeyPending, func(id int64) (*APIKey, error) { return st.ApproveAPIKey(id, admin.ID, testLimits, "") }},
		{"reject", APIKeyPending, func(id int64) (*APIKey, error) { return st.RejectAPIKey(id, admin.ID, "no") }},
		{"limits", APIKeyApproved, func(id int64) (*APIKey, error) { return st.SetAPIKeyLimits(id, testLimits, "") }},
		{"revoke", APIKeyApproved, func(id int64) (*APIKey, error) { return st.RevokeAPIKey(id, admin.ID, "") }},
	}
	states := []APIKeyStatus{APIKeyPending, APIKeyApproved, APIKeyRejected, APIKeyRevoked}
	for i, op := range ops {
		u := mustActiveUser(t, st, string(rune('a'+i))+"@example.org")
		for _, from := range states {
			k := mustRequestKey(t, st, u.ID)
			switch from {
			case APIKeyApproved:
				mustApproveKey(t, st, k.ID, admin.ID)
			case APIKeyRejected:
				if _, err := st.RejectAPIKey(k.ID, admin.ID, ""); err != nil {
					t.Fatal(err)
				}
			case APIKeyRevoked:
				mustApproveKey(t, st, k.ID, admin.ID)
				if _, err := st.RevokeAPIKey(k.ID, admin.ID, ""); err != nil {
					t.Fatal(err)
				}
			}
			_, err := op.do(k.ID)
			if from == op.allowed && err != nil {
				t.Errorf("%s from %s: %v", op.name, from, err)
			}
			if from != op.allowed && !errors.Is(err, ErrAPIKeyTransition) {
				t.Errorf("%s from %s: %v; want ErrAPIKeyTransition", op.name, from, err)
			}
			if err := st.DeleteAPIKey(u.ID, k.ID); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := op.do(9999); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s of a missing key: %v", op.name, err)
		}
	}
}

func TestAPIKeyCaps(t *testing.T) {
	st, _ := newTestStore(t)
	admin := mustActiveUser(t, st, "ada@example.org")
	u := mustActiveUser(t, st, "pat@example.org")
	other := mustActiveUser(t, st, "sam@example.org")

	var pending []*APIKey
	for i := 0; i < 3; i++ {
		pending = append(pending, mustRequestKey(t, st, u.ID))
	}
	if _, err := st.RequestAPIKey(u.ID, testKeyRequest()); !errors.Is(err, ErrAPIKeyPendingLimit) {
		t.Fatalf("4th pending: %v", err)
	}
	mustRequestKey(t, st, other.ID)

	for _, k := range pending {
		mustApproveKey(t, st, k.ID, admin.ID)
	}
	for i := 0; i < 2; i++ {
		mustApproveKey(t, st, mustRequestKey(t, st, u.ID).ID, admin.ID)
	}
	sixth := mustRequestKey(t, st, u.ID)
	if _, err := st.ApproveAPIKey(sixth.ID, admin.ID, testLimits, ""); !errors.Is(err, ErrAPIKeyActiveLimit) {
		t.Fatalf("6th active: %v", err)
	}
	if _, err := st.RevokeAPIKey(pending[0].ID, admin.ID, ""); err != nil {
		t.Fatal(err)
	}
	mustApproveKey(t, st, sixth.ID, admin.ID)
}

func TestAPIKeyValidation(t *testing.T) {
	st, _ := newTestStore(t)
	admin := mustActiveUser(t, st, "ada@example.org")
	u := mustActiveUser(t, st, "pat@example.org")
	var ve *ValidationError

	bad := map[string]func(r *APIKeyRequest){
		"empty name":            func(r *APIKeyRequest) { r.Name = "  " },
		"long name":             func(r *APIKeyRequest) { r.Name = strings.Repeat("é", 81) },
		"newline in name":       func(r *APIKeyRequest) { r.Name = "a\nb" },
		"long URL":              func(r *APIKeyRequest) { r.URL = "https://example.org/" + strings.Repeat("é", 281) },
		"CR in purpose":         func(r *APIKeyRequest) { r.Purpose = "a\rb" },
		"control in name":       func(r *APIKeyRequest) { r.Name = "a\x07b" },
		"invisible in name":     func(r *APIKeyRequest) { r.Name = "a\u200bb" },
		"invalid UTF-8":         func(r *APIKeyRequest) { r.Name = "a\xffb" },
		"empty purpose":         func(r *APIKeyRequest) { r.Purpose = "" },
		"long purpose":          func(r *APIKeyRequest) { r.Purpose = strings.Repeat("a", 1001) },
		"bidi in purpose":       func(r *APIKeyRequest) { r.Purpose = "a\u202eb" },
		"URL without scheme":    func(r *APIKeyRequest) { r.URL = "example.org" },
		"URL with ftp":          func(r *APIKeyRequest) { r.URL = "ftp://example.org" },
		"URL without host":      func(r *APIKeyRequest) { r.URL = "https://" },
		"expected zero":         func(r *APIKeyRequest) { r.ExpectedPerDay = 0 },
		"expected over the max": func(r *APIKeyRequest) { r.ExpectedPerDay = 10_000_001 },
	}
	for name, change := range bad {
		r := testKeyRequest()
		change(&r)
		if _, err := st.RequestAPIKey(u.ID, r); !errors.As(err, &ve) {
			t.Errorf("%s: %v; want *ValidationError", name, err)
		}
	}

	k, err := st.RequestAPIKey(u.ID, APIKeyRequest{Name: " " + strings.Repeat("é", 80) + " ",
		Purpose: strings.Repeat("a", 1000), ExpectedPerDay: 10_000_000, TermsHash: "th"})
	if err != nil {
		t.Fatalf("values at the limits, no URL: %v", err)
	}
	if k.Name != strings.Repeat("é", 80) || k.URL != "" {
		t.Fatalf("stored %q, %q", k.Name, k.URL)
	}

	multi := testKeyRequest()
	multi.Purpose = "line one\nline two \U0001F469\u200d\U0001F4BB"
	multi.URL = "https://example.org/" + strings.Repeat("é", 280)
	if m, err := st.RequestAPIKey(u.ID, multi); err != nil || m.Purpose != multi.Purpose || m.URL != multi.URL {
		t.Fatalf("multi-line purpose, URL of 300: %+v, %v", m, err)
	}

	badLimits := []APIKeyLimits{
		{PerDay: 0, PerMinute: 1, Burst: 1}, {PerDay: 1, PerMinute: 0, Burst: 1}, {PerDay: 1, PerMinute: 1, Burst: 0},
		{PerDay: -1, PerMinute: 1, Burst: 1}, {PerDay: 1, PerMinute: -1, Burst: 1}, {PerDay: 1, PerMinute: 1, Burst: -1},
	}
	longNote := strings.Repeat("a", 501)
	for _, l := range badLimits {
		if _, err := st.ApproveAPIKey(k.ID, admin.ID, l, ""); !errors.As(err, &ve) {
			t.Errorf("approve %+v: %v; want *ValidationError", l, err)
		}
	}
	for _, note := range []string{longNote, "a\x00b"} {
		if _, err := st.ApproveAPIKey(k.ID, admin.ID, testLimits, note); !errors.As(err, &ve) {
			t.Errorf("approve note: %v; want *ValidationError", err)
		}
		if _, err := st.RejectAPIKey(k.ID, admin.ID, note); !errors.As(err, &ve) {
			t.Errorf("reject note: %v; want *ValidationError", err)
		}
	}
	if _, err := st.ApproveAPIKey(k.ID, admin.ID, testLimits, strings.Repeat("a", 500)); err != nil {
		t.Fatalf("note of 500: %v", err)
	}
	if got, err := st.SetAPIKeyLimits(k.ID, testLimits, "line one\nline two"); err != nil || got.Note != "line one\nline two" {
		t.Fatalf("multi-line note: %+v, %v", got, err)
	}
	for _, l := range badLimits {
		if _, err := st.SetAPIKeyLimits(k.ID, l, ""); !errors.As(err, &ve) {
			t.Errorf("limits %+v: %v; want *ValidationError", l, err)
		}
	}
	if _, err := st.SetAPIKeyLimits(k.ID, testLimits, longNote); !errors.As(err, &ve) {
		t.Errorf("limits note: %v; want *ValidationError", err)
	}
	if _, err := st.RevokeAPIKey(k.ID, admin.ID, longNote); !errors.As(err, &ve) {
		t.Errorf("revoke note: %v; want *ValidationError", err)
	}
}

func TestAPIKeyOwnership(t *testing.T) {
	st, _ := newTestStore(t)
	admin := mustActiveUser(t, st, "ada@example.org")
	u := mustActiveUser(t, st, "pat@example.org")
	other := mustActiveUser(t, st, "sam@example.org")
	k := mustRequestKey(t, st, u.ID)
	// Not found, whatever the key's state.
	if _, _, err := st.IssueAPIKeyToken(other.ID, k.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("token of another's pending key: %v", err)
	}
	mustApproveKey(t, st, k.ID, admin.ID)
	if _, _, err := st.IssueAPIKeyToken(other.ID, k.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("token of another's key: %v", err)
	}
	if err := st.DeleteAPIKey(other.ID, k.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete of another's key: %v", err)
	}
	if got, err := st.APIKeysByUser(other.ID); err != nil || len(got) != 0 {
		t.Fatalf("other user's list: %+v, %v", got, err)
	}
	second := mustRequestKey(t, st, u.ID)
	if got, err := st.APIKeysByUser(u.ID); err != nil || len(got) != 2 || got[0].ID != second.ID {
		t.Fatalf("own list, newest first: %+v, %v", got, err)
	}
	if err := st.DeleteAPIKey(u.ID, k.ID); err != nil {
		t.Fatalf("delete own key: %v", err)
	}
	if err := st.DeleteAPIKey(u.ID, k.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestActiveAPIKeysFollowAccount(t *testing.T) {
	st, _ := newTestStore(t)
	admin := mustActiveUser(t, st, "ada@example.org")
	u := mustActiveUser(t, st, "pat@example.org")
	k := mustApproveKey(t, st, mustRequestKey(t, st, u.ID).ID, admin.ID)
	if _, _, err := st.IssueAPIKeyToken(u.ID, k.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetStatus(u.ID, StatusDisabled); err != nil {
		t.Fatal(err)
	}
	if got := activeKeys(t, st); len(got) != 0 {
		t.Fatalf("disabled owner: %+v", got)
	}
	if err := st.SetStatus(u.ID, StatusActive); err != nil {
		t.Fatal(err)
	}
	if got := activeKeys(t, st); len(got) != 1 {
		t.Fatalf("enabled owner: %+v", got)
	}
	if err := st.Delete(u.ID); err != nil {
		t.Fatal(err)
	}
	if all, err := st.AllAPIKeys(); err != nil || len(all) != 0 {
		t.Fatalf("deleted owner: %+v, %v", all, err)
	}
}
