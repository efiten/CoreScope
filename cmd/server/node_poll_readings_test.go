package main

// Fork-only (#2502 stopgap): polled readings in /api/nodes/{pubkey}/battery.

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
)

const pollTestSchema = `CREATE TABLE node_poll_readings (
	node_id TEXT NOT NULL, observer_id TEXT NOT NULL, sampled_at TEXT NOT NULL,
	battery_mv INTEGER, temperature_c REAL, snr REAL, rssi INTEGER, reply_hops INTEGER, method TEXT,
	PRIMARY KEY (node_id, observer_id, sampled_at)) WITHOUT ROWID`

func pollBatteryRequest(t *testing.T, db *DB, pk string) map[string]interface{} {
	t.Helper()
	srv := NewServer(db, &Config{Port: 3000}, NewHub())
	store := NewPacketStore(db, nil)
	if err := store.Load(); err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	srv.store = store
	router := mux.NewRouter()
	srv.RegisterRoutes(router)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/api/nodes/"+pk+"/battery?days=7", nil))
	if w.Code != 200 {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func seedPollNode(t *testing.T, db *DB, pk string, now time.Time) {
	t.Helper()
	if _, err := db.conn.Exec(`INSERT INTO nodes (public_key, name, role, last_seen, first_seen) VALUES (?, 'Polled', 'repeater', ?, ?)`,
		pk, now.Format(time.RFC3339), now.Add(-72*time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
}

func TestNodeBatteryWithoutPollTable(t *testing.T) {
	db := setupTestDB(t)
	now := time.Now().UTC()
	pk := "a1b2c3d4e5f60718"
	seedPollNode(t, db, pk, now)
	body := pollBatteryRequest(t, db, pk)
	if temps, ok := body["temperatures"].([]interface{}); !ok || len(temps) != 0 {
		t.Errorf("temperatures = %v, want an empty list", body["temperatures"])
	}
	if body["status"] != "unknown" {
		t.Errorf("status = %v, want unknown", body["status"])
	}
}

func TestNodeBatteryMergesPollReadings(t *testing.T) {
	db := setupTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	pk := "b1b2c3d4e5f60718"
	obs := "efef7943505052b4"
	seedPollNode(t, db, pk, now)
	// The node is also an observer with one own status sample, 3 h ago.
	db.conn.Exec(`INSERT INTO observers (id, name, last_seen, first_seen) VALUES (?, 'Polled', ?, ?)`,
		strings.ToUpper(pk), now.Format(time.RFC3339), now.Add(-72*time.Hour).Format(time.RFC3339))
	db.conn.Exec(`INSERT INTO observer_metrics (observer_id, timestamp, battery_mv) VALUES (?, ?, ?)`,
		strings.ToUpper(pk), now.Add(-3*time.Hour).Format(time.RFC3339), 4100)
	if _, err := db.conn.Exec(pollTestSchema); err != nil {
		t.Fatal(err)
	}
	ins := `INSERT INTO node_poll_readings (node_id, observer_id, sampled_at, battery_mv, temperature_c, snr) VALUES (?, ?, ?, ?, ?, ?)`
	db.conn.Exec(ins, pk, obs, now.Add(-2*time.Hour).Format(time.RFC3339), 4060, 2.5, 12.7)
	db.conn.Exec(ins, pk, obs, now.Add(-1*time.Hour).Format(time.RFC3339), nil, -1.5, nil)     // temperature only
	db.conn.Exec(ins, pk, obs, now.Add(-10*24*time.Hour).Format(time.RFC3339), 3900, 1.0, nil) // outside 7 days
	db.conn.Exec(ins, "other", obs, now.Add(-time.Hour).Format(time.RFC3339), 3000, 9.9, nil)  // another node

	body := pollBatteryRequest(t, db, pk)
	samples := body["samples"].([]interface{})
	if len(samples) != 2 {
		t.Fatalf("samples = %v, want the own sample and one poll sample", samples)
	}
	first, second := samples[0].(map[string]interface{}), samples[1].(map[string]interface{})
	if first["source"] != "self" || int(first["battery_mv"].(float64)) != 4100 {
		t.Errorf("first sample = %v, want self 4100", first)
	}
	if second["source"] != "poll" || second["observer_id"] != obs || second["snr"].(float64) != 12.7 {
		t.Errorf("second sample = %v, want poll from %s with snr 12.7", second, obs)
	}
	if int(body["latest_mv"].(float64)) != 4060 || body["status"] != "ok" {
		t.Errorf("latest_mv = %v status = %v, want the newest sample 4060 / ok", body["latest_mv"], body["status"])
	}
	temps := body["temperatures"].([]interface{})
	if len(temps) != 2 {
		t.Fatalf("temperatures = %v, want 2", temps)
	}
	if v := temps[1].(map[string]interface{})["temperature_c"].(float64); v != -1.5 {
		t.Errorf("newest temperature = %v, want -1.5", v)
	}
}

func TestMergeBatterySamplesOrdersByTime(t *testing.T) {
	self := []NodeBatterySample{{Timestamp: "2026-11-29T10:00:00Z", BatteryMv: 1}}
	polled := []NodeBatterySample{{Timestamp: "2026-11-29T09:00:00Z", BatteryMv: 2, Source: "poll"}}
	got := mergeBatterySamples(self, polled)
	if len(got) != 2 || got[0].BatteryMv != 2 || got[1].Source != "self" {
		t.Errorf("merged = %+v", got)
	}
	if out := mergeBatterySamples(nil, nil); out == nil || len(out) != 0 {
		t.Errorf("empty merge = %#v, want an empty non-nil slice", out)
	}
}
