package users

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// API keys (docs/specs/2026-12-30-api-access-design.md): a user requests one,
// an admin approves it, the user then creates the token. Rejected and revoked
// keys keep their row.

type APIKeyStatus string

const (
	APIKeyPending  APIKeyStatus = "pending"
	APIKeyApproved APIKeyStatus = "approved"
	APIKeyRejected APIKeyStatus = "rejected"
	APIKeyRevoked  APIKeyStatus = "revoked"
)

// APIKeyTokenPrefix starts every raw API key.
const APIKeyTokenPrefix = "csk_"

const (
	maxPendingAPIKeys  = 3 // per user
	maxApprovedAPIKeys = 5 // per user
	apiKeyShownPrefix  = 12
	maxAPIKeyName      = 80
	maxAPIKeyURL       = 300
	maxAPIKeyPurpose   = 1000
	maxAPIKeyNote      = 500
	maxAPIKeyExpected  = 10_000_000
)

var (
	ErrAPIKeyPendingLimit = errors.New("users: pending API key limit reached")
	ErrAPIKeyActiveLimit  = errors.New("users: active API key limit reached")
	ErrAPIKeyTransition   = errors.New("users: action not allowed in the API key's state")
)

// APIKeyRequest is what a user fills in.
type APIKeyRequest struct {
	Name           string
	URL            string // optional
	Purpose        string
	ExpectedPerDay int
	TermsHash      string // hash of the accepted terms text
}

// APIKeyLimits is what an admin grants.
type APIKeyLimits struct {
	PerDay    int
	PerMinute int
	Burst     int
	LiveFeed  bool
}

// APIKey is one row of the api_keys table.
type APIKey struct {
	ID     int64
	UserID int64
	APIKeyRequest
	APIKeyLimits
	Status     APIKeyStatus
	Note       string // the reviewer's note, shown to the owner
	Prefix     string // start of the token, to recognise it
	TokenHash  string // "" without a token
	TermsAt    time.Time
	CreatedAt  time.Time
	DecidedAt  *time.Time
	ReviewerID *int64
}

const apiKeyCols = `id, user_id, name, url, purpose, expected_per_day, status, note, token_hash, prefix,
	per_day, per_minute, burst, live_feed, terms_hash, terms_at, created_at, decided_at, reviewer_id`

func scanAPIKey(row rowScanner) (*APIKey, error) {
	var k APIKey
	var status string
	var token sql.NullString
	var termsAt, created int64
	var decided, reviewer sql.NullInt64
	if err := row.Scan(&k.ID, &k.UserID, &k.Name, &k.URL, &k.Purpose, &k.ExpectedPerDay, &status, &k.Note, &token, &k.Prefix,
		&k.PerDay, &k.PerMinute, &k.Burst, &k.LiveFeed, &k.TermsHash, &termsAt, &created, &decided, &reviewer); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	k.Status = APIKeyStatus(status)
	k.TokenHash = token.String
	k.TermsAt, k.CreatedAt = fromUnix(termsAt), fromUnix(created)
	k.DecidedAt = fromNullUnix(decided)
	k.ReviewerID = nullableID(reviewer)
	return &k, nil
}

// cleanAPIText trims raw and refuses invalid UTF-8, control and invisible
// characters and more than max characters. With multiline, "\n" is allowed.
func cleanAPIText(field, raw string, max int, multiline bool) (string, error) {
	v := strings.TrimSpace(raw)
	checked := v
	if multiline {
		checked = strings.ReplaceAll(v, "\n", "")
	}
	switch {
	case !utf8.ValidString(v):
		return "", &ValidationError{Msg: field + " is not valid text"}
	case utf8.RuneCountInString(v) > max:
		return "", &ValidationError{Msg: fmt.Sprintf("%s must be at most %d characters", field, max)}
	case hasInvisible(checked):
		return "", &ValidationError{Msg: field + " contains invisible or control characters"}
	}
	return v, nil
}

func validateAPIKeyRequest(r APIKeyRequest) (APIKeyRequest, error) {
	var err error
	if r.Name, err = cleanAPIText("name", r.Name, maxAPIKeyName, false); err != nil {
		return r, err
	}
	if r.Purpose, err = cleanAPIText("purpose", r.Purpose, maxAPIKeyPurpose, true); err != nil {
		return r, err
	}
	if r.Name == "" || r.Purpose == "" {
		return r, &ValidationError{Msg: "name and purpose are required"}
	}
	r.URL = strings.TrimSpace(r.URL)
	if utf8.RuneCountInString(r.URL) > maxAPIKeyURL {
		return r, &ValidationError{Msg: fmt.Sprintf("URL must be at most %d characters", maxAPIKeyURL)}
	}
	if r.URL != "" {
		u, err := url.Parse(r.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || hasInvisible(r.URL) {
			return r, &ValidationError{Msg: "URL must start with http:// or https://"}
		}
	}
	if r.ExpectedPerDay < 1 || r.ExpectedPerDay > maxAPIKeyExpected {
		return r, &ValidationError{Msg: fmt.Sprintf("expected requests per day must be between 1 and %d", maxAPIKeyExpected)}
	}
	return r, nil
}

func validateAPIKeyLimits(l APIKeyLimits) error {
	if l.PerDay < 1 || l.PerMinute < 1 || l.Burst < 1 {
		return &ValidationError{Msg: "daily limit, per-minute limit and burst must be above zero"}
	}
	return nil
}

// RequestAPIKey stores a pending key for userID.
func (s *Store) RequestAPIKey(userID int64, r APIKeyRequest) (*APIKey, error) {
	r, err := validateAPIKeyRequest(r)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM api_keys WHERE user_id = ? AND status = 'pending'`, userID).Scan(&n); err != nil {
		return nil, err
	}
	if n >= maxPendingAPIKeys {
		return nil, ErrAPIKeyPendingLimit
	}
	now := unix(s.now())
	res, err := tx.Exec(`INSERT INTO api_keys (user_id, name, url, purpose, expected_per_day, status, terms_hash, terms_at, created_at)
		VALUES (?, ?, ?, ?, ?, 'pending', ?, ?, ?)`, userID, r.Name, r.URL, r.Purpose, r.ExpectedPerDay, r.TermsHash, now, now)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	k, err := scanAPIKey(tx.QueryRow(`SELECT `+apiKeyCols+` FROM api_keys WHERE id = ?`, id))
	if err != nil {
		return nil, err
	}
	return k, tx.Commit()
}

// changeAPIKey runs apply on a key in state from, in one transaction, and
// returns the changed row. With owner set, another user's key is ErrNotFound.
func (s *Store) changeAPIKey(id int64, owner *int64, from APIKeyStatus, apply func(*sql.Tx, *APIKey) error) (*APIKey, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	const q = `SELECT ` + apiKeyCols + ` FROM api_keys WHERE id = ?`
	k, err := scanAPIKey(tx.QueryRow(q, id))
	if err != nil {
		return nil, err
	}
	if owner != nil && k.UserID != *owner {
		return nil, ErrNotFound
	}
	if k.Status != from {
		return nil, ErrAPIKeyTransition
	}
	if err := apply(tx, k); err != nil {
		return nil, err
	}
	if k, err = scanAPIKey(tx.QueryRow(q, id)); err != nil {
		return nil, err
	}
	return k, tx.Commit()
}

// ApproveAPIKey grants limits to a pending key.
func (s *Store) ApproveAPIKey(id, reviewer int64, l APIKeyLimits, note string) (*APIKey, error) {
	if err := validateAPIKeyLimits(l); err != nil {
		return nil, err
	}
	note, err := cleanAPIText("note", note, maxAPIKeyNote, true)
	if err != nil {
		return nil, err
	}
	return s.changeAPIKey(id, nil, APIKeyPending, func(tx *sql.Tx, k *APIKey) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM api_keys WHERE user_id = ? AND status = 'approved'`, k.UserID).Scan(&n); err != nil {
			return err
		}
		if n >= maxApprovedAPIKeys {
			return ErrAPIKeyActiveLimit
		}
		_, err := tx.Exec(`UPDATE api_keys SET status = 'approved', per_day = ?, per_minute = ?, burst = ?, live_feed = ?,
			note = ?, reviewer_id = ?, decided_at = ? WHERE id = ?`,
			l.PerDay, l.PerMinute, l.Burst, l.LiveFeed, note, reviewer, unix(s.now()), id)
		return err
	})
}

// SetAPIKeyLimits replaces the limits and note of an approved key.
func (s *Store) SetAPIKeyLimits(id int64, l APIKeyLimits, note string) (*APIKey, error) {
	if err := validateAPIKeyLimits(l); err != nil {
		return nil, err
	}
	note, err := cleanAPIText("note", note, maxAPIKeyNote, true)
	if err != nil {
		return nil, err
	}
	return s.changeAPIKey(id, nil, APIKeyApproved, func(tx *sql.Tx, _ *APIKey) error {
		_, err := tx.Exec(`UPDATE api_keys SET per_day = ?, per_minute = ?, burst = ?, live_feed = ?, note = ? WHERE id = ?`,
			l.PerDay, l.PerMinute, l.Burst, l.LiveFeed, note, id)
		return err
	})
}

// RejectAPIKey refuses a pending key.
func (s *Store) RejectAPIKey(id, reviewer int64, note string) (*APIKey, error) {
	return s.endAPIKey(id, reviewer, note, APIKeyPending, APIKeyRejected)
}

// RevokeAPIKey ends an approved key and drops its token hash.
func (s *Store) RevokeAPIKey(id, reviewer int64, note string) (*APIKey, error) {
	return s.endAPIKey(id, reviewer, note, APIKeyApproved, APIKeyRevoked)
}

func (s *Store) endAPIKey(id, reviewer int64, note string, from, to APIKeyStatus) (*APIKey, error) {
	note, err := cleanAPIText("note", note, maxAPIKeyNote, true)
	if err != nil {
		return nil, err
	}
	return s.changeAPIKey(id, nil, from, func(tx *sql.Tx, _ *APIKey) error {
		_, err := tx.Exec(`UPDATE api_keys SET status = ?, token_hash = NULL, note = ?, reviewer_id = ?, decided_at = ? WHERE id = ?`,
			string(to), note, reviewer, unix(s.now()), id)
		return err
	})
}

// IssueAPIKeyToken creates the token of the user's approved key, replacing
// any earlier one. raw is returned once; only its hash is stored.
func (s *Store) IssueAPIKeyToken(userID, id int64) (raw string, k *APIKey, err error) {
	tok, _, err := NewToken()
	if err != nil {
		return "", nil, err
	}
	raw = APIKeyTokenPrefix + tok
	k, err = s.changeAPIKey(id, &userID, APIKeyApproved, func(tx *sql.Tx, _ *APIKey) error {
		_, err := tx.Exec(`UPDATE api_keys SET token_hash = ?, prefix = ? WHERE id = ?`, HashToken(raw), raw[:apiKeyShownPrefix], id)
		return err
	})
	if err != nil {
		return "", nil, err
	}
	return raw, k, nil
}

// DeleteAPIKey removes the user's key, whatever its state.
func (s *Store) DeleteAPIKey(userID, id int64) error {
	return expectOne(s.db.Exec(`DELETE FROM api_keys WHERE id = ? AND user_id = ?`, id, userID))
}

// APIKeysByUser returns the user's keys, newest first.
func (s *Store) APIKeysByUser(userID int64) ([]APIKey, error) {
	return s.queryAPIKeys(`SELECT `+apiKeyCols+` FROM api_keys WHERE user_id = ? ORDER BY created_at DESC, id DESC`, userID)
}

// AllAPIKeys returns every key, newest first.
func (s *Store) AllAPIKeys() ([]APIKey, error) {
	return s.queryAPIKeys(`SELECT ` + apiKeyCols + ` FROM api_keys ORDER BY created_at DESC, id DESC`)
}

// ActiveAPIKeys returns the keys that give access: approved, with a token,
// owner active.
func (s *Store) ActiveAPIKeys() ([]APIKey, error) {
	return s.queryAPIKeys(`SELECT ` + apiKeyCols + ` FROM api_keys WHERE status = 'approved' AND token_hash IS NOT NULL
		AND user_id IN (SELECT id FROM users WHERE status = 'active') ORDER BY id`)
}

func (s *Store) queryAPIKeys(q string, args ...any) ([]APIKey, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIKey
	for rows.Next() {
		k, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *k)
	}
	return out, rows.Err()
}
