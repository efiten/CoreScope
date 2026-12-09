package main

// Fork-only stopgap (not for upstream): readings that polling observers publish
// on meshcore/<iata>/<observer>/battery (v:1, openHop plugin and firmware) and
// .../telemetry (v:2, firmware), written to nodes.battery_mv and
// nodes.temperature_c. Remove when upstream #2502 settles a standard and
// CoreScope implements it.

import (
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"time"
)

const (
	pollReadingsMaxBatch = 64
	pollReadingsMaxAge   = 2 * time.Hour
	pollReadingsMaxAhead = 5 * time.Minute
	pollReadingsMaxMv    = 10000
	pollReadingsMinTempC = -60.0
	pollReadingsMaxTempC = 125.0
	// pollReadingsDefaultDays bounds node_poll_readings when the config sets
	// no retentionDays.
	pollReadingsDefaultDays = 30
)

// PollReadingsConfig lists the observers whose poll readings are trusted. The
// readings are unauthenticated JSON, so only listed observers are accepted.
type PollReadingsConfig struct {
	Enabled       bool     `json:"enabled"`
	Observers     []string `json:"observers"`
	RetentionDays int      `json:"retentionDays"`
}

// PollReadingsRetentionDays is how long node_poll_readings rows are kept.
func (c *Config) PollReadingsRetentionDays() int {
	if c.PollReadings != nil && c.PollReadings.RetentionDays > 0 {
		return c.PollReadings.RetentionDays
	}
	return pollReadingsDefaultDays
}

// PollReadingsObserverAllowed reports whether readings from this observer key
// are stored. Default false.
func (c *Config) PollReadingsObserverAllowed(observerID string) bool {
	if c.PollReadings == nil || !c.PollReadings.Enabled {
		return false
	}
	for _, o := range c.PollReadings.Observers {
		if strings.EqualFold(strings.TrimSpace(o), observerID) {
			return true
		}
	}
	return false
}

// isPollReadingsTopic matches meshcore/<iata>/<observer>/battery|telemetry.
func isPollReadingsTopic(parts []string) bool {
	return len(parts) == 4 && parts[0] == "meshcore" && parts[1] != "client" &&
		(parts[3] == "battery" || parts[3] == "telemetry")
}

// pollReading is one row of node_poll_readings.
type pollReading struct {
	NodeID, ObserverID, SampledAt, Method string
	BatteryMv, Rssi, ReplyHops            *int
	TemperatureC, Snr                     *float64
}

type pollReadingStore interface {
	UpdateNodeTelemetry(pubKey string, batteryMv *int, temperatureC *float64) error
	InsertPollReading(r pollReading) error
}

// pollReadingsTables records which stores have node_poll_readings, so a
// store opened without the feature writes no history (kept here rather than
// as a Store field to leave the shared db.go untouched).
var pollReadingsTables sync.Map

const pollReadingsSchema = `
	CREATE TABLE IF NOT EXISTS node_poll_readings (
		node_id       TEXT NOT NULL,
		observer_id   TEXT NOT NULL,
		sampled_at    TEXT NOT NULL,
		battery_mv    INTEGER,
		temperature_c REAL,
		snr           REAL,
		rssi          INTEGER,
		reply_hops    INTEGER,
		method        TEXT,
		PRIMARY KEY (node_id, observer_id, sampled_at)
	) WITHOUT ROWID;
	CREATE INDEX IF NOT EXISTS idx_npr_prune ON node_poll_readings(sampled_at);`

// EnsurePollReadingsTable creates node_poll_readings (fork-only, #2502).
func (s *Store) EnsurePollReadingsTable() error {
	if _, err := s.db.Exec(pollReadingsSchema); err != nil {
		return fmt.Errorf("create node_poll_readings: %w", err)
	}
	pollReadingsTables.Store(s, true)
	return nil
}

// InsertPollReading adds one reading; a repeat of the same node, observer and
// sampled_at is ignored. A no-op when the table was never ensured.
func (s *Store) InsertPollReading(r pollReading) error {
	if _, ok := pollReadingsTables.Load(s); !ok {
		return nil
	}
	_, err := s.db.Exec(`INSERT OR IGNORE INTO node_poll_readings
		(node_id, observer_id, sampled_at, battery_mv, temperature_c, snr, rssi, reply_hops, method)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.NodeID, r.ObserverID, r.SampledAt, r.BatteryMv, r.TemperatureC, r.Snr, r.Rssi, r.ReplyHops, pollNullString(r.Method))
	if err != nil {
		s.Stats.WriteErrors.Add(1)
	}
	return err
}

// PruneOldPollReadings deletes rows older than days (by sampled_at, stored as
// RFC3339 UTC so the comparison is lexicographic). 0 disables.
func (s *Store) PruneOldPollReadings(days int) (int64, error) {
	if days <= 0 {
		return 0, nil
	}
	if _, ok := pollReadingsTables.Load(s); !ok {
		return 0, nil
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -days).Format(time.RFC3339)
	res, err := s.db.Exec(`DELETE FROM node_poll_readings WHERE sampled_at < ?`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune node_poll_readings: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// pollRejectLogMax bounds pollRejectLog.last; at the cap the map is cleared,
// which at worst logs a known observer once more.
const pollRejectLogMax = 1000

// pollRejectLog rate-limits the log line for readings from observers that are
// not in pollReadings.observers: at most once an hour per observer, so the
// operator sees who is ready to be added without one line per message.
type pollRejectLog struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (r *pollRejectLog) due(observerID string, now time.Time) bool {
	key := strings.ToLower(observerID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.last[key]; ok && now.Sub(t) < time.Hour {
		return false
	}
	if r.last == nil || len(r.last) >= pollRejectLogMax {
		r.last = make(map[string]time.Time)
	}
	r.last[key] = now
	return true
}

var pollRejected pollRejectLog

// startPollReadings creates the history table and prunes it at startup and
// daily. Does nothing when the feature is off.
func startPollReadings(store *Store, cfg *Config) {
	if cfg.PollReadings == nil || !cfg.PollReadings.Enabled {
		return
	}
	if err := store.EnsurePollReadingsTable(); err != nil {
		log.Printf("[poll-readings] %v; readings update nodes only", err)
		return
	}
	days := cfg.PollReadingsRetentionDays()
	prune := func() {
		if n, err := store.PruneOldPollReadings(days); err != nil {
			log.Printf("[prune] %v", err)
		} else if n > 0 {
			log.Printf("[prune] deleted %d node_poll_readings older than %d days", n, days)
		}
	}
	prune()
	go func() {
		for range time.Tick(24 * time.Hour) {
			prune()
		}
	}()
	log.Printf("[poll-readings] enabled for %d observer(s), history kept %d days", len(cfg.PollReadings.Observers), days)
}

// handlePollReadings stores the valid readings of one message and returns how
// many it stored. The envelope must carry v 1 or 2 and an origin_id equal to
// the topic's observer; a bad reading is skipped, the rest still count.
func handlePollReadings(store pollReadingStore, tag, observerID string, msg map[string]interface{}, now time.Time) int {
	if v, _ := msg["v"].(float64); v != 1 && v != 2 {
		return 0
	}
	if origin, _ := msg["origin_id"].(string); !strings.EqualFold(origin, observerID) {
		return 0
	}
	readings, ok := msg["readings"].([]interface{})
	if !ok || len(readings) == 0 || len(readings) > pollReadingsMaxBatch {
		return 0
	}
	stored := 0
	for _, raw := range readings {
		r, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		nodeID, _ := r["node_id"].(string)
		nodeID = strings.ToLower(nodeID)
		sampledAt, fresh := pollSampleTime(r["sampled_at"], now)
		if !targetPubkeyRe.MatchString(nodeID) || !fresh {
			continue
		}
		mv := pollBatteryMv(r["battery_mv"])
		tc := pollTemperatureC(r["temperature_c"])
		if mv == nil && tc == nil {
			continue
		}
		if err := store.UpdateNodeTelemetry(nodeID, mv, tc); err != nil {
			log.Printf("MQTT [%s] poll reading for %.8s: %v", tag, nodeID, err)
			continue
		}
		method, _ := r["method"].(string)
		if err := store.InsertPollReading(pollReading{
			NodeID: nodeID, ObserverID: strings.ToLower(observerID), SampledAt: sampledAt,
			Method: method, BatteryMv: mv, TemperatureC: tc,
			Snr: pollFloat(r["snr"]), Rssi: pollInt(r["rssi"]), ReplyHops: pollInt(r["reply_hops"]),
		}); err != nil {
			log.Printf("MQTT [%s] poll reading history for %.8s: %v", tag, nodeID, err)
		}
		stored++
	}
	return stored
}

// pollSampleTime normalises sampled_at to RFC3339 UTC and reports whether it
// lies within the accepted window around now.
func pollSampleTime(v interface{}, now time.Time) (string, bool) {
	s, _ := v.(string)
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return "", false
	}
	ok := now.Sub(t) <= pollReadingsMaxAge && t.Sub(now) <= pollReadingsMaxAhead
	return t.UTC().Format(time.RFC3339), ok
}

func pollFloat(v interface{}) *float64 {
	f, ok := v.(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return &f
}

func pollInt(v interface{}) *int {
	f, ok := v.(float64)
	if !ok || f != math.Trunc(f) || math.Abs(f) > 1e6 {
		return nil
	}
	i := int(f)
	return &i
}

// pollBatteryMv is nil for an absent, zero (v:1 "no voltage"), fractional or
// out-of-range value.
func pollBatteryMv(v interface{}) *int {
	f, ok := v.(float64)
	if !ok || f != math.Trunc(f) || f <= 0 || f > pollReadingsMaxMv {
		return nil
	}
	mv := int(f)
	return &mv
}

func pollTemperatureC(v interface{}) *float64 {
	f, ok := v.(float64)
	if !ok || f < pollReadingsMinTempC || f > pollReadingsMaxTempC {
		return nil
	}
	return &f
}

func pollNullString(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}
