package main

// Fork-only: readings that polling observers publish on
// meshcore/<iata>/<observer>/battery (v:1) and .../telemetry (v:2), written to
// nodes.battery_mv / nodes.temperature_c. Stopgap until upstream #2502 settles
// a standard; remove it when the upstream implementation lands.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	pollObsUpper = "51C9A1B2C3D4E5F60718293A4B5C6D7E8F90A1B2C3D4E5F60718293A4B5CCA28"
	pollObsLower = "51c9a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5cca28"
	pollNodeA    = "49a98584fce5adf64eaf8a043a14c242445a1640cfd48f70ce0b8df3968dc0d0"
	pollNodeB    = "e3adeca4be702cfb93db342241672662d9c59c60ebf469aaae4d89ccd6169af8"
)

var pollNow = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

func pollCfg(enabled bool, observers ...string) *Config {
	return &Config{PollReadings: &PollReadingsConfig{Enabled: enabled, Observers: observers}}
}

func pollMsg(t *testing.T, s string) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("bad test JSON: %v", err)
	}
	return m
}

func nodeTelemetry(t *testing.T, store *Store, pk string) (sql.NullInt64, sql.NullFloat64) {
	t.Helper()
	var mv sql.NullInt64
	var tc sql.NullFloat64
	if err := store.db.QueryRow(`SELECT battery_mv, temperature_c FROM nodes WHERE public_key = ?`, pk).Scan(&mv, &tc); err != nil {
		t.Fatalf("read telemetry %s: %v", pk, err)
	}
	return mv, tc
}

func TestPollReadingsObserverAllowed(t *testing.T) {
	if pollCfg(true, pollObsLower).PollReadingsObserverAllowed(pollObsUpper) != true {
		t.Error("listed observer (case-insensitive) must be allowed")
	}
	if pollCfg(false, pollObsLower).PollReadingsObserverAllowed(pollObsLower) {
		t.Error("disabled config must allow nobody")
	}
	if pollCfg(true, pollObsLower).PollReadingsObserverAllowed(pollNodeA) {
		t.Error("unlisted observer must not be allowed")
	}
	if (&Config{}).PollReadingsObserverAllowed(pollObsLower) {
		t.Error("absent config must allow nobody")
	}
}

func TestHandlePollReadingsV1Battery(t *testing.T) {
	store := openNeighborsStore(t)
	seedNode(t, store, pollNodeA)
	seedNode(t, store, pollNodeB)

	// The openHop plugin's v:1 envelope: battery_mv always present.
	msg := pollMsg(t, `{"v":1,"origin":"BE-BRE-ON8AR","origin_id":"`+pollObsLower+`",
		"timestamp":"2026-11-29T09:59:00Z","plugin":"openhop.corescope_observer_plus/0.11.1",
		"readings":[
		 {"node_id":"`+pollNodeA+`","battery_mv":4095,"source":"poll","reply_hops":0,"method":"telemetry","sampled_at":"2026-11-29T09:58:00Z","temperature_c":-1.2},
		 {"node_id":"`+pollNodeB+`","battery_mv":4080,"source":"poll","reply_hops":0,"method":"status","sampled_at":"2026-11-29T09:57:00Z"}]}`)
	n := handlePollReadings(store, "test", pollObsUpper, msg, pollNow)
	if n != 2 {
		t.Fatalf("stored %d readings, want 2", n)
	}
	if mv, tc := nodeTelemetry(t, store, pollNodeA); mv.Int64 != 4095 || !tc.Valid || tc.Float64 != -1.2 {
		t.Errorf("node A = %v / %v, want 4095 / -1.2", mv, tc)
	}
	if mv, tc := nodeTelemetry(t, store, pollNodeB); mv.Int64 != 4080 || tc.Valid {
		t.Errorf("node B = %v / %v, want 4080 / NULL", mv, tc)
	}
}

func TestHandlePollReadingsV2TemperatureOnlyKeepsBattery(t *testing.T) {
	store := openNeighborsStore(t)
	seedNode(t, store, pollNodeA)
	mv0 := 4100
	if err := store.UpdateNodeTelemetry(pollNodeA, &mv0, nil); err != nil {
		t.Fatal(err)
	}
	// Firmware v:2 on /telemetry: battery_mv absent when the reply had no voltage.
	msg := pollMsg(t, `{"v":2,"origin_id":"`+pollObsUpper+`","timestamp":"2026-11-29T09:59:00Z",
		"readings":[{"node_id":"`+pollNodeA+`","source":"poll","method":"telemetry","sampled_at":"2026-11-29T09:58:30Z","temperature_c":21.5,"snr":9.2,"rssi":-87}],
		"sig":"00"}`)
	if n := handlePollReadings(store, "test", pollObsLower, msg, pollNow); n != 1 {
		t.Fatalf("stored %d, want 1", n)
	}
	if mv, tc := nodeTelemetry(t, store, pollNodeA); mv.Int64 != 4100 || tc.Float64 != 21.5 {
		t.Errorf("node A = %v / %v, want battery kept 4100 and temperature 21.5", mv, tc)
	}
}

func TestHandlePollReadingsRejectsEnvelope(t *testing.T) {
	store := openNeighborsStore(t)
	seedNode(t, store, pollNodeA)
	reading := `[{"node_id":"` + pollNodeA + `","battery_mv":4000,"sampled_at":"2026-11-29T09:58:00Z"}]`
	cases := map[string]string{
		"origin_id differs from topic": `{"v":1,"origin_id":"` + pollNodeB + `","readings":` + reading + `}`,
		"unknown version":              `{"v":3,"origin_id":"` + pollObsLower + `","readings":` + reading + `}`,
		"missing version":              `{"origin_id":"` + pollObsLower + `","readings":` + reading + `}`,
		"readings not a list":          `{"v":1,"origin_id":"` + pollObsLower + `","readings":{}}`,
	}
	for name, body := range cases {
		if n := handlePollReadings(store, "test", pollObsLower, pollMsg(t, body), pollNow); n != 0 {
			t.Errorf("%s: stored %d, want 0", name, n)
		}
	}
	if mv, _ := nodeTelemetry(t, store, pollNodeA); mv.Valid {
		t.Errorf("battery written by a rejected envelope: %v", mv)
	}
}

func TestHandlePollReadingsSkipsBadReadingsKeepsGood(t *testing.T) {
	store := openNeighborsStore(t)
	seedNode(t, store, pollNodeA)
	seedNode(t, store, pollNodeB)
	msg := pollMsg(t, `{"v":1,"origin_id":"`+pollObsLower+`","readings":[
		{"node_id":"not-a-key","battery_mv":4000,"sampled_at":"2026-11-29T09:58:00Z"},
		{"node_id":"`+pollNodeB+`","battery_mv":4000,"sampled_at":"2026-11-29T07:00:00Z"},
		{"node_id":"`+pollNodeB+`","battery_mv":4000,"sampled_at":"2026-11-29T10:10:00Z"},
		{"node_id":"`+pollNodeB+`","battery_mv":4000},
		{"node_id":"`+pollNodeB+`","battery_mv":0,"sampled_at":"2026-11-29T09:58:00Z"},
		{"node_id":"`+pollNodeB+`","battery_mv":12000,"temperature_c":200,"sampled_at":"2026-11-29T09:58:00Z"},
		{"node_id":"`+pollNodeB+`","battery_mv":4000.5,"sampled_at":"2026-11-29T09:58:00Z"},
		{"node_id":"`+pollNodeA+`","battery_mv":3950,"sampled_at":"2026-11-29T09:58:00Z"}]}`)
	if n := handlePollReadings(store, "test", pollObsLower, msg, pollNow); n != 1 {
		t.Fatalf("stored %d, want 1 (only the last reading is valid)", n)
	}
	if mv, _ := nodeTelemetry(t, store, pollNodeA); mv.Int64 != 3950 {
		t.Errorf("node A battery = %v, want 3950", mv)
	}
	if mv, tc := nodeTelemetry(t, store, pollNodeB); mv.Valid || tc.Valid {
		t.Errorf("node B written by an invalid reading: %v / %v", mv, tc)
	}
}

func TestHandlePollReadingsCapsBatch(t *testing.T) {
	store := openNeighborsStore(t)
	seedNode(t, store, pollNodeA)
	var readings []interface{}
	for i := 0; i < pollReadingsMaxBatch+1; i++ {
		readings = append(readings, map[string]interface{}{
			"node_id": pollNodeA, "battery_mv": float64(4000), "sampled_at": "2026-11-29T09:58:00Z",
		})
	}
	msg := map[string]interface{}{"v": float64(1), "origin_id": pollObsLower, "readings": readings}
	if n := handlePollReadings(store, "test", pollObsLower, msg, pollNow); n != 0 {
		t.Errorf("stored %d from an oversized batch, want 0", n)
	}
}

func TestIsPollReadingsTopic(t *testing.T) {
	yes := []string{"meshcore/LGG/" + pollObsUpper + "/battery", "meshcore/LGG/" + pollObsUpper + "/telemetry"}
	no := []string{"meshcore/LGG/" + pollObsUpper + "/packets", "meshcore/LGG/" + pollObsUpper + "/polling",
		"meshcore/client/" + pollObsUpper + "/battery", "meshcore/LGG/battery"}
	for _, topic := range yes {
		if !isPollReadingsTopic(strings.Split(topic, "/")) {
			t.Errorf("%s should be a poll readings topic", topic)
		}
	}
	for _, topic := range no {
		if isPollReadingsTopic(strings.Split(topic, "/")) {
			t.Errorf("%s should not be a poll readings topic", topic)
		}
	}
}

func pollRows(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.db.Query(`SELECT node_id, observer_id, sampled_at, COALESCE(battery_mv, -1), COALESCE(temperature_c, -999), COALESCE(snr, -999), COALESCE(rssi, 0), COALESCE(reply_hops, -1), COALESCE(method, '') FROM node_poll_readings ORDER BY node_id, sampled_at`)
	if err != nil {
		t.Fatalf("query node_poll_readings: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var node, obs, at, method string
		var mv, rssi, hops int
		var tc, snr float64
		if err := rows.Scan(&node, &obs, &at, &mv, &tc, &snr, &rssi, &hops, &method); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%.8s %.8s %s %d %.1f %.1f %d %d %s", node, obs, at, mv, tc, snr, rssi, hops, method))
	}
	return out
}

func TestHandlePollReadingsRecordsHistory(t *testing.T) {
	store := openNeighborsStore(t)
	if err := store.EnsurePollReadingsTable(); err != nil {
		t.Fatal(err)
	}
	seedNode(t, store, pollNodeA)
	msg := pollMsg(t, `{"v":1,"origin_id":"`+pollObsUpper+`","readings":[
		{"node_id":"`+pollNodeA+`","battery_mv":4080,"reply_hops":0,"method":"telemetry","sampled_at":"2026-11-29T10:59:31+01:00","snr":12.7,"rssi":-88,"temperature_c":-1.7},
		{"node_id":"`+pollNodeB+`","method":"telemetry","sampled_at":"2026-11-29T09:30:00Z","temperature_c":2.5}]}`)
	if n := handlePollReadings(store, "test", pollObsLower, msg, pollNow); n != 2 {
		t.Fatalf("stored %d, want 2", n)
	}
	// The same message again (a QoS 1 redelivery) adds no rows.
	handlePollReadings(store, "test", pollObsLower, msg, pollNow)
	got := pollRows(t, store)
	want := []string{
		"49a98584 51c9a1b2 2026-11-29T09:59:31Z 4080 -1.7 12.7 -88 0 telemetry",
		"e3adeca4 51c9a1b2 2026-11-29T09:30:00Z -1 2.5 -999.0 0 -1 telemetry",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestPruneOldPollReadings(t *testing.T) {
	store := openNeighborsStore(t)
	if err := store.EnsurePollReadingsTable(); err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().AddDate(0, 0, -31).Format(time.RFC3339)
	fresh := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	for _, at := range []string{old, fresh} {
		mv := 4000
		if err := store.InsertPollReading(pollReading{NodeID: pollNodeA, ObserverID: pollObsLower, SampledAt: at, BatteryMv: &mv}); err != nil {
			t.Fatal(err)
		}
	}
	n, err := store.PruneOldPollReadings(30)
	if err != nil || n != 1 {
		t.Fatalf("pruned %d (%v), want 1", n, err)
	}
	if got := pollRows(t, store); len(got) != 1 || !strings.Contains(got[0], fresh) {
		t.Errorf("left %v, want only the fresh row", got)
	}
	if n, _ := store.PruneOldPollReadings(0); n != 0 {
		t.Errorf("0 days must not prune, pruned %d", n)
	}
}

func TestPollReadingsRetentionDays(t *testing.T) {
	if d := pollCfg(true).PollReadingsRetentionDays(); d != 30 {
		t.Errorf("default = %d, want 30", d)
	}
	c := pollCfg(true)
	c.PollReadings.RetentionDays = 7
	if d := c.PollReadingsRetentionDays(); d != 7 {
		t.Errorf("configured = %d, want 7", d)
	}
}

// A message from an observer that is not in pollReadings.observers is still
// dropped, but logged at most once an hour per observer, so the operator can
// see who is ready to be added.
func TestPollRejectLogOncePerHourPerObserver(t *testing.T) {
	var r pollRejectLog
	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	if !r.due(pollObsUpper, t0) {
		t.Fatal("first rejection must log")
	}
	if r.due(pollObsLower, t0.Add(30*time.Minute)) {
		t.Fatal("same observer (any case) within the hour must not log again")
	}
	if !r.due(pollNodeA, t0.Add(30*time.Minute)) {
		t.Fatal("another observer must log")
	}
	if !r.due(pollObsUpper, t0.Add(time.Hour)) {
		t.Fatal("same observer after an hour must log again")
	}
}

// The map stays bounded however many keys publish.
func TestPollRejectLogBounded(t *testing.T) {
	var r pollRejectLog
	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for i := 0; i < pollRejectLogMax+10; i++ {
		r.due(fmt.Sprintf("%064x", i), t0)
	}
	if n := len(r.last); n > pollRejectLogMax {
		t.Fatalf("map holds %d keys, max %d", n, pollRejectLogMax)
	}
}
