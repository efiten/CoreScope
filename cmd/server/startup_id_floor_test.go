package main

import (
	"fmt"
	"sort"
	"testing"
	"time"
)

// The cold load starts at the oldest id whose last_seen is in the window. An
// old packet heard again recently has a low id with stale rows after it: it
// must load, and the stale rows must not.
func TestStartupLoadsWindowFromItsOldestID(t *testing.T) {
	d := newDualTestDB(t)
	now := time.Now().UTC()
	ages := []time.Duration{ // by id, from 1
		300 * time.Hour, // below the window's oldest id
		time.Minute,     // old id, heard a minute ago
		200 * time.Hour, // stale, between ids of the window
		30 * time.Hour,  // background chunk
		26 * time.Hour,
		100 * time.Hour,
		2 * time.Hour,
		time.Hour,
	}
	for i, age := range ages {
		id, at := i+1, now.Add(-age)
		d.exec(t, `INSERT INTO transmissions (id, raw_hex, hash, first_seen, route_type, payload_type, decoded_json, last_seen) VALUES (?, 'aa', ?, ?, 1, 2, '{}', ?)`,
			id, fmt.Sprintf("hash%d", id), now.Add(-400*time.Hour).Add(time.Duration(id)*time.Hour).Format(time.RFC3339), at.Unix())
		d.exec(t, `INSERT INTO observations (id, transmission_id, direction, path_json, timestamp) VALUES (?, ?, 'rx', '[]', ?)`, id, id, at.Unix())
	}
	ids := func(s *PacketStore) []int {
		var out []int
		for _, tx := range s.packets {
			out = append(out, tx.ID)
		}
		sort.Ints(out)
		return out
	}
	for _, capMB := range []int{0, 100} { // without and with the memory-cap window
		hot := requireSame(t, d, "LoadChunked", func(db *DB) ([]int, error) {
			s := NewPacketStore(db, &PacketStoreConfig{HotStartupHours: 24, RetentionHours: 72, MaxMemoryMB: capMB})
			err := s.LoadChunked(1)
			return ids(s), err
		})
		if fmt.Sprint(hot) != "[2 7 8]" {
			t.Errorf("cap %d MB: hot load holds %v, want [2 7 8]", capMB, hot)
		}
		all := requireSame(t, d, "RunStartupLoad", func(db *DB) ([]int, error) {
			s := NewPacketStore(db, &PacketStoreConfig{HotStartupHours: 24, RetentionHours: 72, MaxMemoryMB: capMB})
			err := s.RunStartupLoad(0)
			return ids(s), err
		})
		if fmt.Sprint(all) != "[2 4 5 7 8]" {
			t.Errorf("cap %d MB: after the background load the store holds %v, want [2 4 5 7 8]", capMB, all)
		}
	}
}
