package users

import (
	"crypto/rand"
	"fmt"
)

// apiMigrations is the schema for API access. It has its own version table,
// api_access_schema, so it never collides with the numbers in migrations.
// Forward-only, like migrations.
var apiMigrations = [][]string{
	{ // v1: keys, usage counters and server secrets
		`CREATE TABLE IF NOT EXISTS api_keys (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			url TEXT NOT NULL DEFAULT '',
			purpose TEXT NOT NULL,
			expected_per_day INTEGER NOT NULL,
			status TEXT NOT NULL CHECK (status IN ('pending','approved','rejected','revoked')),
			note TEXT NOT NULL DEFAULT '',
			token_hash TEXT UNIQUE,
			prefix TEXT NOT NULL DEFAULT '',
			per_day INTEGER NOT NULL DEFAULT 0,
			per_minute INTEGER NOT NULL DEFAULT 0,
			burst INTEGER NOT NULL DEFAULT 0,
			live_feed INTEGER NOT NULL DEFAULT 0,
			terms_hash TEXT NOT NULL,
			terms_at INTEGER NOT NULL,
			created_at INTEGER NOT NULL,
			decided_at INTEGER,
			reviewer_id INTEGER REFERENCES users(id) ON DELETE SET NULL
		)`,
		`CREATE INDEX IF NOT EXISTS api_keys_user ON api_keys(user_id)`,
		`CREATE TABLE IF NOT EXISTS api_usage (
			kind TEXT NOT NULL CHECK (kind IN ('key','account')),
			owner_id INTEGER NOT NULL,
			day TEXT NOT NULL,
			requests INTEGER NOT NULL,
			bytes INTEGER NOT NULL,
			refused INTEGER NOT NULL,
			PRIMARY KEY (kind, owner_id, day)
		)`,
		`CREATE TABLE IF NOT EXISTS api_visitor_days (
			day TEXT PRIMARY KEY,
			addresses INTEGER NOT NULL,
			limited INTEGER NOT NULL,
			refused INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS api_unkeyed_usage (
			day TEXT NOT NULL,
			address TEXT NOT NULL,
			user_agent TEXT NOT NULL,
			requests INTEGER NOT NULL,
			bytes INTEGER NOT NULL,
			PRIMARY KEY (day, address, user_agent)
		)`,
		`CREATE TABLE IF NOT EXISTS server_secrets (
			name TEXT PRIMARY KEY,
			secret BLOB NOT NULL
		)`,
		// api_usage has no foreign key (owner_id is a user or a key), so
		// these remove the counters with their owner. The key trigger also
		// fires when a deleted user cascades to api_keys.
		`CREATE TRIGGER IF NOT EXISTS api_usage_user_removed AFTER DELETE ON users BEGIN
			DELETE FROM api_usage WHERE kind = 'account' AND owner_id = OLD.id;
		END`,
		`CREATE TRIGGER IF NOT EXISTS api_usage_key_removed AFTER DELETE ON api_keys BEGIN
			DELETE FROM api_usage WHERE kind = 'key' AND owner_id = OLD.id;
		END`,
	},
}

// ServerSecret returns the 32-byte secret stored under name, creating it on
// first use.
func (s *Store) ServerSecret(name string) ([]byte, error) {
	fresh := make([]byte, 32)
	if _, err := rand.Read(fresh); err != nil {
		return nil, fmt.Errorf("users: server secret %s: %w", name, err)
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO server_secrets (name, secret) VALUES (?, ?)`, name, fresh); err != nil {
		return nil, fmt.Errorf("users: server secret %s: %w", name, err)
	}
	var secret []byte
	if err := s.db.QueryRow(`SELECT secret FROM server_secrets WHERE name = ?`, name).Scan(&secret); err != nil {
		return nil, fmt.Errorf("users: server secret %s: %w", name, err)
	}
	return secret, nil
}
