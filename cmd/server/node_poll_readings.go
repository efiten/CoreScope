package main

// Fork-only stopgap (#2502): battery and temperature readings that polling
// observers publish, recorded by the ingestor in node_poll_readings, merged
// into /api/nodes/{pubkey}/battery. Remove with the ingestor side when the
// upstream standard lands. Works unchanged when the table does not exist.

import (
	"database/sql"
	"sort"
	"strings"
	"time"
)

// NodeTemperatureSample is one temperature reading of a node.
type NodeTemperatureSample struct {
	Timestamp    string  `json:"timestamp"`
	TemperatureC float64 `json:"temperature_c"`
	Source       string  `json:"source"`
	ObserverID   string  `json:"observer_id,omitempty"`
}

const nodePollReadingsSQL = `
		SELECT sampled_at, battery_mv, temperature_c, observer_id, snr
		FROM node_poll_readings
		WHERE node_id = ? AND sampled_at >= ?
		ORDER BY sampled_at ASC`

func (db *DB) hasPollReadingsTable() bool {
	var n int
	err := db.conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'node_poll_readings'`).Scan(&n)
	return err == nil && n > 0
}

// GetNodePollReadings returns the node's polled battery and temperature
// samples since the given RFC3339 time; both nil when the table is absent.
func (db *DB) GetNodePollReadings(pubkey, since string) ([]NodeBatterySample, []NodeTemperatureSample, error) {
	if pubkey == "" || !db.hasPollReadingsTable() {
		return nil, nil, nil
	}
	rows, err := db.conn.Query(nodePollReadingsSQL, strings.ToLower(pubkey), since)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var batt []NodeBatterySample
	var temps []NodeTemperatureSample
	for rows.Next() {
		var ts, obs string
		var mv sql.NullInt64
		var tc, snr sql.NullFloat64
		if err := rows.Scan(&ts, &mv, &tc, &obs, &snr); err != nil {
			return nil, nil, err
		}
		if mv.Valid && mv.Int64 > 0 {
			s := NodeBatterySample{Timestamp: ts, BatteryMv: int(mv.Int64), Source: "poll", ObserverID: obs}
			if snr.Valid {
				v := snr.Float64
				s.Snr = &v
			}
			batt = append(batt, s)
		}
		if tc.Valid {
			temps = append(temps, NodeTemperatureSample{Timestamp: ts, TemperatureC: tc.Float64, Source: "poll", ObserverID: obs})
		}
	}
	return batt, temps, rows.Err()
}

// mergeBatterySamples marks the node's own samples as source "self" and
// merges the polled ones in, ordered by time.
func mergeBatterySamples(self, polled []NodeBatterySample) []NodeBatterySample {
	out := make([]NodeBatterySample, 0, len(self)+len(polled))
	for _, s := range self {
		if s.Source == "" {
			s.Source = "self"
		}
		out = append(out, s)
	}
	out = append(out, polled...)
	sort.SliceStable(out, func(i, j int) bool {
		return sampleTime(out[i].Timestamp).Before(sampleTime(out[j].Timestamp))
	})
	return out
}

func sampleTime(ts string) time.Time {
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return t
	}
	t, _ := time.Parse("2006-01-02 15:04:05", ts)
	return t
}
