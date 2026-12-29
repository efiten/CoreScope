package main

import (
	"database/sql"
	"fmt"
	"math"
	"math/rand"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/meshcore-analyzer/dbx/dbxtest"
)

// channelPageDB holds n messages in one channel. A report repeated after its
// first observation has raised last_seen above the latest observation.
func channelPageDB(t testing.TB, conn *sql.DB, n int, rng *rand.Rand) *DB {
	t.Helper()
	exec := func(q string) {
		t.Helper()
		if _, err := conn.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DROP TABLE IF EXISTS transmissions`)
	exec(`DROP TABLE IF EXISTS observations`)
	exec(`CREATE TABLE transmissions (id INTEGER PRIMARY KEY, channel_hash TEXT, payload_type INTEGER, last_seen INTEGER NOT NULL DEFAULT 0)`)
	exec(`CREATE TABLE observations (transmission_id INTEGER, timestamp INTEGER)`)
	var txs, obs []string
	for i := 1; i <= n; i++ {
		latest := 0
		for o := rng.Intn(6); o > 0; o-- { // a message may have none left
			ts := 1000 + i/3 + rng.Intn(20) // many ties
			obs = append(obs, fmt.Sprintf("(%d,%d)", i, ts))
			latest = max(latest, ts)
		}
		lastSeen := max(latest, 1000+i/3)
		if rng.Intn(4) == 0 {
			lastSeen += rng.Intn(200)
		}
		txs = append(txs, fmt.Sprintf("(%d,'#c',5,%d)", i, lastSeen))
	}
	for table, rows := range map[string][]string{"transmissions": txs, "observations": obs} {
		for part := range slices.Chunk(rows, 500) {
			exec(`INSERT INTO ` + table + ` VALUES ` + strings.Join(part, ","))
		}
	}
	exec(`CREATE INDEX idx_observations_tx_ts ON observations(transmission_id, timestamp)`)
	exec(`CREATE INDEX idx_tx_channel_last_seen ON transmissions(channel_hash, last_seen DESC, id DESC) WHERE payload_type = 5`)
	return &DB{conn: conn, isV3: true, hasLastSeen: true}
}

func channelPageSQLite(t testing.TB) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "ch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func onBothBackends(t *testing.T, run func(t *testing.T, conn *sql.DB)) {
	t.Run("sqlite", func(t *testing.T) { run(t, channelPageSQLite(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, dbxtest.OpenPostgres(t)) })
}

// Reading by last_seen must select exactly the page that ordering by the
// latest observation selects, also where the two differ.
func TestNewestChannelTxIDsMatchesFullOrder(t *testing.T) {
	onBothBackends(t, func(t *testing.T, conn *sql.DB) {
		rng := rand.New(rand.NewSource(1))
		for round := 0; round < 20; round++ {
			db := channelPageDB(t, conn, 1+rng.Intn(600), rng)
			full := &DB{conn: conn, isV3: true} // hasLastSeen=false: ordered in SQL
			for _, page := range [][2]int{{1, 0}, {50, 0}, {50, 50}, {7, 123}, {50, 10000}, {50, math.MaxInt}} {
				for _, filter := range []string{"", " AND t.id % 3 = ?"} {
					var args []interface{}
					if filter != "" {
						args = []interface{}{0}
					}
					want, err := full.newestChannelTxIDs("#c", filter, args, page[0], page[1])
					if err != nil {
						t.Fatal(err)
					}
					got, err := db.newestChannelTxIDs("#c", filter, args, page[0], page[1])
					if err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(got, want) {
						t.Fatalf("round %d limit %d offset %d filter %q:\n got %v\nwant %v", round, page[0], page[1], filter, got, want)
					}
				}
			}
		}
	})
}

// More rows with a raised last_seen than the first read has room for: the page
// needs a second, larger read.
func TestNewestChannelTxIDsReadsOnWhenLastSeenIsAhead(t *testing.T) {
	onBothBackends(t, func(t *testing.T, conn *sql.DB) {
		db := channelPageDB(t, conn, 1000, rand.New(rand.NewSource(4)))
		if _, err := conn.Exec(`UPDATE transmissions SET last_seen = 9000 + id WHERE id <= ?`, 3*channelPageSlack); err != nil {
			t.Fatal(err)
		}
		full := &DB{conn: conn, isV3: true}
		want, err := full.newestChannelTxIDs("#c", "", nil, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		got, err := db.newestChannelTxIDs("#c", "", nil, 10, 0)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("got %v (%v), want %v", got, err, want)
		}
	})
}

// Until the ingestor has backfilled last_seen, it says nothing.
func TestNewestChannelTxIDsBeforeBackfill(t *testing.T) {
	onBothBackends(t, func(t *testing.T, conn *sql.DB) {
		db := channelPageDB(t, conn, 60, rand.New(rand.NewSource(2)))
		want, err := db.newestChannelTxIDs("#c", "", nil, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(`UPDATE transmissions SET last_seen = 0 WHERE id = ?`, want[0]); err != nil {
			t.Fatal(err)
		}
		got, err := db.newestChannelTxIDs("#c", "", nil, 10, 0)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("got %v (%v), want %v", got, err, want)
		}
	})
}

// A row without observations that never got a last_seen does not make the
// channel take the slow way for good, and does not change the page.
func TestNewestChannelTxIDsWithUnobservedRow(t *testing.T) {
	onBothBackends(t, func(t *testing.T, conn *sql.DB) {
		db := channelPageDB(t, conn, 600, rand.New(rand.NewSource(5)))
		if _, err := conn.Exec(`INSERT INTO transmissions VALUES (1000, '#c', 5, 0)`); err != nil {
			t.Fatal(err)
		}
		full := &DB{conn: conn, isV3: true}
		want, err := full.newestChannelTxIDs("#c", "", nil, 100, 0)
		if err != nil {
			t.Fatal(err)
		}
		// Tells the two ways apart: SQL puts row 1 first now, the read by
		// last_seen does not reach it.
		if _, err := conn.Exec(`INSERT INTO observations VALUES (1, 999999)`); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(`UPDATE transmissions SET last_seen = 1 WHERE id = 1`); err != nil {
			t.Fatal(err)
		}
		got, err := db.newestChannelTxIDs("#c", "", nil, 1, 0)
		if err != nil || len(got) != 1 || got[0] == 1 {
			t.Fatalf("got %v (%v): the channel was ordered in SQL", got, err)
		}
		if _, err := conn.Exec(`DELETE FROM observations WHERE timestamp = 999999`); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(`UPDATE transmissions SET last_seen = 5000 WHERE id = 1`); err != nil {
			t.Fatal(err)
		}
		if got, err = db.newestChannelTxIDs("#c", "", nil, 100, 0); err != nil || !slices.Equal(got, want) {
			t.Fatalf("got %v (%v), want %v", got, err, want)
		}
	})
}

// SQLite keeps an observation time that is not an integer as it is. The page
// is then the one SQL orders, not an error.
func TestNewestChannelTxIDsWithTextOrRealTime(t *testing.T) {
	for _, ts := range []string{"'2026-03-25T00:00:00Z'", "1005.5"} {
		conn := channelPageSQLite(t)
		db := channelPageDB(t, conn, 60, rand.New(rand.NewSource(6)))
		if _, err := conn.Exec(`INSERT INTO observations VALUES (60, ` + ts + `)`); err != nil {
			t.Fatal(err)
		}
		full := &DB{conn: conn, isV3: true}
		want, err := full.newestChannelTxIDs("#c", "", nil, 60, 0)
		if err != nil {
			t.Fatal(err)
		}
		got, err := db.newestChannelTxIDs("#c", "", nil, 60, 0)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("time %s: got %v (%v), want %v", ts, got, err, want)
		}
		// The ingestor's backfill (tx_last_seen_backfill_v1) copies the time.
		if _, err := conn.Exec(`UPDATE transmissions SET last_seen = 0 WHERE id = 60`); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(`UPDATE transmissions SET last_seen = COALESCE((
			SELECT MAX(timestamp) FROM observations WHERE transmission_id = transmissions.id), last_seen)
			WHERE last_seen = 0`); err != nil {
			t.Fatal(err)
		}
		got, err = db.newestChannelTxIDs("#c", "", nil, 60, 0)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("time %s in last_seen: got %v (%v), want %v", ts, got, err, want)
		}
	}
}

// Requests for the same uncached page share one query and its result.
func TestGetChannelMessagesSharesOneQuery(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	seedTestData(t, db)
	var channel string
	if err := db.conn.QueryRow(`SELECT channel_hash FROM transmissions WHERE payload_type = 5 AND channel_hash IS NOT NULL LIMIT 1`).Scan(&channel); err != nil {
		t.Fatal(err)
	}
	want, total, err := db.GetChannelMessages(channel, 10, 0)
	if err != nil || total == 0 {
		t.Fatal(total, err)
	}
	db.msgCache = nil
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, n, err := db.GetChannelMessages(channel, 10, 0)
			if err != nil || n != total || fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("got %v, %d, %v; want %v, %d", got, n, err, want, total)
			}
		}()
	}
	wg.Wait()
}

func BenchmarkNewestChannelTxIDs(b *testing.B) {
	db := channelPageDB(b, channelPageSQLite(b), 20000, rand.New(rand.NewSource(3)))
	for name, d := range map[string]*DB{"ordered-in-sql": {conn: db.conn, isV3: true}, "by-last-seen": db} {
		b.Run(name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				if ids, err := d.newestChannelTxIDs("#c", "", nil, 100, 0); err != nil || len(ids) != 100 {
					b.Fatal(len(ids), err)
				}
			}
		})
	}
}
