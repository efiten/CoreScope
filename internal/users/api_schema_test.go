package users

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

var apiTables = []string{"api_keys", "api_usage", "api_visitor_days", "api_unkeyed_usage", "server_secrets"}

func openAt(t *testing.T, path string) *Store {
	t.Helper()
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// addKeyAndUsage gives the user one API key, with a usage row for the account
// and one for the key.
func addKeyAndUsage(t *testing.T, st *Store, userID int64) int64 {
	t.Helper()
	res, err := st.db.Exec(`INSERT INTO api_keys (user_id, name, purpose, expected_per_day, status, terms_hash, terms_at, created_at)
		VALUES (?, 'n', 'p', 1, 'approved', 'h', 1, 1)`, userID)
	if err != nil {
		t.Fatalf("insert key: %v", err)
	}
	keyID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT OR IGNORE INTO api_usage (kind, owner_id, day, requests, bytes, refused)
		VALUES ('account', ?, '2026-01-01', 1, 1, 0), ('key', ?, '2026-01-01', 1, 1, 0)`, userID, keyID); err != nil {
		t.Fatalf("insert usage: %v", err)
	}
	return keyID
}

func usageRows(t *testing.T, st *Store, kind string, ownerID int64) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM api_usage WHERE kind = ? AND owner_id = ?`, kind, ownerID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAPIUsageGoesWithItsOwner(t *testing.T) {
	st, _ := newTestStore(t)
	first, err := st.CreatePending("u1@example.org", "U1", "x")
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.CreatePending("u2@example.org", "U2", "x")
	if err != nil {
		t.Fatal(err)
	}
	deletedKey := addKeyAndUsage(t, st, first.ID)
	keptKey := addKeyAndUsage(t, st, second.ID)

	if _, err := st.db.Exec(`DELETE FROM api_keys WHERE id = ?`, deletedKey); err != nil {
		t.Fatal(err)
	}
	if n := usageRows(t, st, "key", deletedKey); n != 0 {
		t.Fatalf("usage of the deleted key: %d rows", n)
	}
	if a, b := usageRows(t, st, "account", first.ID), usageRows(t, st, "key", keptKey); a != 1 || b != 1 {
		t.Fatalf("after key delete: account %d, other key %d", a, b)
	}

	cascaded := addKeyAndUsage(t, st, first.ID)
	if err := st.Delete(first.ID); err != nil {
		t.Fatal(err)
	}
	if a, k := usageRows(t, st, "account", first.ID), usageRows(t, st, "key", cascaded); a != 0 || k != 0 {
		t.Fatalf("after user delete: account %d, key %d", a, k)
	}
	if a, k := usageRows(t, st, "account", second.ID), usageRows(t, st, "key", keptKey); a != 1 || k != 1 {
		t.Fatalf("other user's rows: account %d, key %d", a, k)
	}
	// cascaded was the highest key id; it must not be handed out again.
	if next := addKeyAndUsage(t, st, second.ID); next <= cascaded {
		t.Fatalf("key id %d reused (deleted id was %d)", next, cascaded)
	}
}

func TestAPISchemaLeavesUsersVersionAlone(t *testing.T) {
	st, _ := newTestStore(t)
	if v, err := st.SchemaVersion(); err != nil || v != len(migrations) {
		t.Fatalf("SchemaVersion = %d, %v; want %d", v, err, len(migrations))
	}
	var v int
	if err := st.db.QueryRow(`SELECT version FROM api_access_schema`).Scan(&v); err != nil || v != len(apiMigrations) {
		t.Fatalf("api_access_schema = %d, %v; want %d", v, err, len(apiMigrations))
	}
}

func TestAPISchemaOnExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.db")
	st := openAt(t, path)
	if _, err := st.CreatePending("u1@example.org", "U1", "x"); err != nil {
		t.Fatal(err)
	}
	for _, table := range append([]string{"api_access_schema"}, apiTables...) {
		if _, err := st.db.Exec(`DROP TABLE ` + table); err != nil {
			t.Fatalf("drop %s: %v", table, err)
		}
	}
	st.Close()

	st = openAt(t, path)
	for _, table := range apiTables {
		var n int
		if err := st.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
	}
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM users WHERE email = 'u1@example.org'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("existing user count = %d, %v", n, err)
	}

	// Both owner triggers work again: the one on users outlived the tables.
	u, err := st.CreatePending("u2@example.org", "U2", "x")
	if err != nil {
		t.Fatal(err)
	}
	keyID := addKeyAndUsage(t, st, u.ID)
	if err := st.Delete(u.ID); err != nil {
		t.Fatal(err)
	}
	if a, k := usageRows(t, st, "account", u.ID), usageRows(t, st, "key", keyID); a != 0 || k != 0 {
		t.Fatalf("after user delete: account %d, key %d", a, k)
	}
}

func TestAPISchemaNewerRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.db")
	st := openAt(t, path)
	if _, err := st.db.Exec(`UPDATE api_access_schema SET version = 99`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st, err := Open(path)
	if err == nil {
		st.Close()
		t.Fatal("Open accepted a newer api_access_schema")
	}
	if !strings.Contains(err.Error(), "api_access_schema") {
		t.Fatalf("error does not name api_access_schema: %v", err)
	}
}

func TestServerSecretStable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.db")
	st := openAt(t, path)
	first, err := st.ServerSecret("visitor")
	if err != nil || len(first) != 32 {
		t.Fatalf("ServerSecret: %d bytes, %v", len(first), err)
	}
	st.Close()

	st = openAt(t, path)
	again, err := st.ServerSecret("visitor")
	if err != nil || !bytes.Equal(first, again) {
		t.Fatalf("secret changed after reopening: %v", err)
	}
	other, err := st.ServerSecret("other")
	if err != nil || len(other) != 32 || bytes.Equal(first, other) {
		t.Fatalf("other name: %d bytes, same=%v, %v", len(other), bytes.Equal(first, other), err)
	}
}
