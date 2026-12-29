package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/meshcore-analyzer/dbschema"
)

// queryIndexUpgrade returns the path of a database with rows from before the
// index change: without the new indexes and the record of the migration. The
// statements run last, statistics among them if the test wants any.
func queryIndexUpgrade(t *testing.T, stmts ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "upgrade.db")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.WaitForAsyncMigrations()
	for _, stmt := range append([]string{
		`DROP INDEX idx_tx_channel_last_seen`, `DROP INDEX idx_tx_channel_first_seen`,
		`DROP INDEX idx_tx_advert_pubkey_seen`, `DROP INDEX idx_nodes_newest`,
		`DELETE FROM _async_migrations WHERE name = 'query_indexes_v1'`,
		`INSERT INTO nodes (public_key, last_seen) VALUES ('aa', '2026-03-25T00:00:00Z'), ('bb', '2026-03-25T00:00:00Z')`,
		`INSERT INTO transmissions (raw_hex, hash, first_seen, payload_type, channel_hash, from_pubkey) VALUES
			('aa', 'h4', '2026-03-25T00:00:00Z', 4, NULL, 'aa'), ('aa', 'h5', '2026-03-25T00:00:00Z', 5, '#c', NULL)`,
	}, stmts...) {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return path
}

// newIndexesWithStats opens path and counts the new indexes with statistics
// after the migration.
func newIndexesWithStats(t *testing.T, path string, analysisLimit int) (n int) {
	t.Helper()
	s, err := openSQLiteStore(path, 300, analysisLimit)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.WaitForAsyncMigrations()
	if !s.hasPlannerStats() {
		return 0
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM sqlite_stat1 WHERE idx IN
		('idx_tx_channel_last_seen', 'idx_tx_channel_first_seen', 'idx_tx_advert_pubkey_seen', 'idx_nodes_newest')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// db.analysisLimit below zero switches statistics off, here too.
func TestQueryIndexes_AnalysisLimit(t *testing.T) {
	for limit, want := range map[int]int{defaultAnalysisLimit: 4, 100: 4, -1: 0} {
		if n := newIndexesWithStats(t, queryIndexUpgrade(t, "ANALYZE"), limit); n != want {
			t.Errorf("limit %d: %d new indexes have statistics, want %d", limit, n, want)
		}
	}
}

// The first statistics of a database can be built between two index builds.
func TestQueryIndexes_FirstStatisticsDuringTheBuilds(t *testing.T) {
	path := queryIndexUpgrade(t)
	builds := dbschema.QueryIndexStatements
	defer func() { dbschema.QueryIndexStatements = builds }()
	dbschema.QueryIndexStatements = slices.Insert(slices.Clone(builds), 2, "ANALYZE")
	if n := newIndexesWithStats(t, path, defaultAnalysisLimit); n != 4 {
		t.Fatalf("%d new indexes have statistics, want 4", n)
	}
}

// A database from before the index change: the old indexes exist and the
// migration has not run. OpenStore must build the replacements, drop the old
// ones, and leave a second start with nothing to do.
func TestQueryIndexes_UpgradeReplacesOldIndexes(t *testing.T) {
	old := map[string]string{
		"idx_transmissions_channel_hash_payload": "transmissions(channel_hash, payload_type)",
		"idx_tx_channel_hash":                    "transmissions(channel_hash) WHERE payload_type = 5",
		"idx_nodes_last_seen":                    "nodes(last_seen)",
		"idx_transmissions_hash":                 "transmissions(hash)",
		"idx_observations_transmission_id":       "observations(transmission_id)",
		"idx_observations_observer_idx":          "observations(observer_idx)",
		"idx_crf_track":                          "client_rf_samples(rx_pubkey, sampled_at)",
	}
	added := []string{"idx_tx_channel_last_seen", "idx_tx_channel_first_seen", "idx_tx_advert_pubkey_seen", "idx_nodes_newest"}

	path := filepath.Join(t.TempDir(), "upgrade.db")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	s.WaitForAsyncMigrations()
	for _, name := range added {
		if _, err := s.db.Exec("DROP INDEX " + name); err != nil {
			t.Fatal(err)
		}
	}
	for name, on := range old {
		if _, err := s.db.Exec("CREATE INDEX IF NOT EXISTS " + name + " ON " + on); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec("DELETE FROM _async_migrations WHERE name = 'query_indexes_v1'"); err != nil {
		t.Fatal(err)
	}
	// Statistics are per index with rows, and from before the upgrade.
	if _, err := s.db.Exec(`INSERT INTO nodes (public_key, last_seen) VALUES ('aa', '2026-03-25T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	for _, payloadType := range []int{4, 5} {
		if _, err := s.db.Exec(`INSERT INTO transmissions (raw_hex, hash, first_seen, payload_type, channel_hash, from_pubkey)
			VALUES ('aa', ?, '2026-03-25T00:00:00Z', ?, '#c', 'aa')`, payloadType, payloadType); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec("ANALYZE"); err != nil {
		t.Fatal(err)
	}
	s.Close()

	for start := 1; start <= 2; start++ {
		s, err = OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		s.WaitForAsyncMigrations()
		has := func(name string) bool {
			var n int
			if err := s.db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?", name).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n > 0
		}
		for name := range old {
			if has(name) {
				t.Errorf("start %d: %s still exists", start, name)
			}
		}
		for _, name := range added {
			if !has(name) {
				t.Errorf("start %d: %s is missing", start, name)
			}
			var n int
			if err := s.db.QueryRow("SELECT COUNT(*) FROM sqlite_stat1 WHERE idx = ?", name).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 1 {
				t.Errorf("start %d: %s has %d statistics rows, want 1", start, name, n)
			}
		}
		s.Close()
	}
}

// A database without statistics must stay without: EnsurePlannerStats builds
// them for every index, but only when there are none.
func TestQueryIndexes_LeavesFirstStatisticsToEnsurePlannerStats(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	if s.hasPlannerStats() {
		t.Fatal("the index migration created sqlite_stat1")
	}
}
