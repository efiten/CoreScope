package main

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"
)

// scopeAuditOddPaths are path_json values and the hops they hold.
var scopeAuditOddPaths = []struct {
	path string
	hops []string
}{
	{`["A1B2","c3D4","E5F60718"]`, []string{"A1B2", "c3D4", "E5F60718"}},
	{`["A1B2"]`, []string{"A1B2"}},
	{`["A1","A1B","A1B2"]`, []string{"A1B2"}},
	{`["A1B2","A1B2"]`, []string{"A1B2", "A1B2"}},
	{`[]`, nil},
	{`[ ]`, nil},
	{` [ "A1B2" , "C3D4" ] `, []string{"A1B2", "C3D4"}},
	{`["A1B2", "C3D4"]`, []string{"A1B2", "C3D4"}},
	{`["\u00411B2"]`, []string{"A1B2"}},
	{`["A1B2","x\"y,z"]`, []string{"A1B2", `x"y,z`}},
	{`["zzzz","éééé","éé"]`, []string{"zzzz", "éééé"}},
	{`["A1B2",null,"C3D4"]`, []string{"A1B2", "C3D4"}},
	{`["A1B2",123,1234,-123]`, []string{"A1B2", "1234", "-123"}},
	{`["A1B2",["A1B2"],[1]]`, []string{"A1B2", `["A1B2"]`}},
	{`["A1B2","C3D4"`, nil},
	{`["A1B2","C3D4",]`, nil},
	{`["A1B2""C3D4"]`, nil},
	{`["A1B2","C3D4"]]`, nil},
	{`["A1B2","C3D4]`, nil},
	{`"A1B2"]`, nil},
	{`["`, nil},
	{`[`, nil},
	{``, nil},
	{`{"a":"A1B2"}`, nil},
	{`"A1B2"`, nil},
	{`1234`, nil},
	{`null`, nil},
	{`not json`, nil},
}

func pathHopStrings(path string) (out []string) {
	for _, h := range appendUsableHops(nil, []byte(path)) {
		out = append(out, string(h))
	}
	return out
}

func TestAppendUsableHops(t *testing.T) {
	for _, tc := range append(scopeAuditOddPaths[:len(scopeAuditOddPaths):len(scopeAuditOddPaths)],
		// The backends did not agree on these when they split the path.
		struct {
			path string
			hops []string
		}{`["A1B2",true,false,1.50]`, []string{"A1B2", "1.50"}}) {
		if got := pathHopStrings(tc.path); !slices.Equal(got, tc.hops) {
			t.Errorf("%s: %q, want %q", tc.path, got, tc.hops)
		}
	}
	// The hops of an invalid path are taken back, those before it stay.
	got := appendUsableHops([][]byte{[]byte("FFFF")}, []byte(`["A1B2",]`))
	if len(got) != 1 || string(got[0]) != "FFFF" {
		t.Errorf("after an invalid path: %q", got)
	}
}

// Splitting the paths in Go finds the hops the scan found when each backend
// unnested them in SQL, and the audit is the same on both, also with
// transmissions of one second, a NULL path and a region filter.
func TestScopeAuditPathsAsUnnestedInSQL(t *testing.T) {
	d := newDualTestDB(t)
	d.exec(t, `INSERT INTO observers (idx, id, name, iata, last_seen, first_seen) VALUES
		(1, 'obs-sfo', 'San Francisco', 'SFO', ?, ?), (2, 'obs-bru', 'Brussels', 'BRU', ?, ?)`,
		pgsISO(0), pgsISO(-time.Hour), pgsISO(0), pgsISO(-time.Hour))
	scopes := []any{"#be", nil, "", "#de"}
	for i := 0; i <= len(scopeAuditOddPaths); i++ {
		id := i + 1
		d.exec(t, `INSERT INTO transmissions (id, raw_hex, hash, first_seen, route_type, payload_type, payload_version, scope_name)
			VALUES (?, 'AA', ?, ?, ?, 5, 1, ?)`, id, fmt.Sprintf("path%d", id), pgsISO(time.Duration(i/8)*time.Second), i%2, scopes[i%4])
		for observer := 1; observer <= 2; observer++ {
			if observer == 2 && i%3 != 0 {
				continue // Brussels hears less
			}
			var path any // NULL for the last one
			if i < len(scopeAuditOddPaths) {
				path = scopeAuditOddPaths[(i+observer-1)%len(scopeAuditOddPaths)].path
			}
			d.exec(t, `INSERT INTO observations (transmission_id, observer_idx, path_json, timestamp) VALUES (?, ?, ?, ?)`,
				id, observer, path, pgsEpoch(time.Duration(i)*time.Second))
		}
	}
	since := pgsISO(-time.Hour)

	hops := func(db *DB, query string, split bool) map[int64][]string {
		t.Helper()
		rows, err := db.conn.QueryContext(context.Background(), query, since)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[int64][]string{}
		for rows.Next() {
			var id int64
			var v string
			if err := rows.Scan(&id, &v); err != nil {
				t.Fatal(err)
			}
			if !split {
				out[id] = append(out[id], v)
			} else if h := pathHopStrings(v); h != nil {
				out[id] = append(out[id], h...)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		for _, h := range out {
			slices.Sort(h)
		}
		return out
	}
	const from = `SELECT t.id, je.value FROM transmissions t JOIN observations o ON o.transmission_id = t.id `
	where := ` WHERE t.first_seen >= ? AND ` + scopeConformanceForwarderRouteTypesSQL + ` AND LENGTH(je.value) >= 4`
	for _, b := range []struct {
		db    *DB
		inSQL string
	}{
		{d.sqlite, from + `JOIN json_each(o.path_json) je` + where + ` AND json_valid(o.path_json) AND json_array_length(o.path_json) > 0`},
		{d.pg, from + `CROSS JOIN LATERAL jsonb_array_elements_text(
			CASE WHEN o.path_json IS JSON ARRAY THEN o.path_json::jsonb ELSE '[]'::jsonb END) AS je(value)` + where},
	} {
		want := hops(b.db, b.inSQL, false)
		got := hops(b.db, scopeAuditForwarderScanQuery, true)
		if len(want) == 0 || !reflect.DeepEqual(got, want) {
			t.Errorf("postgres=%v:\n split in Go  %v\n split in SQL %v", b.db.isPostgres(), got, want)
		}
	}

	type result struct {
		Aggs     map[string]*scopeAuditTargetAgg
		Evidence map[string]int
	}
	heard := map[string]int{}
	for _, region := range []string{"", "SFO", "BRU", "ZZZ"} {
		var codes []string
		if region != "" {
			codes = []string{region}
		}
		got := requireSame(t, d, "audit "+region, func(db *DB) (result, error) {
			aggs, evidence, err := NewPacketStore(db, &PacketStoreConfig{}).ScopeAuditForwardingHeardIn(since, []string{pgsNodeA, pgsNodeB}, codes)
			return result{aggs, evidence}, err
		})
		for _, n := range got.Evidence {
			heard[region] += n
		}
	}
	if heard[""] < heard["SFO"] || heard["SFO"] <= heard["BRU"] || heard["BRU"] == 0 || heard["ZZZ"] != 0 {
		t.Errorf("transmissions with a usable hop per region: %v", heard)
	}
}

// Of more unmatched packets than one target keeps, both backends keep the
// oldest, whatever order they read them in.
func TestScopeAuditKeepsTheOldestUnmatched(t *testing.T) {
	d := newDualTestDB(t)
	n := 2*scopeVerifyMaxPacketsPerTarget + 100
	for id := 1; id <= n; id++ { // the newest has the lowest id, two share each second
		d.exec(t, `INSERT INTO transmissions (id, raw_hex, hash, first_seen, route_type, payload_type, payload_version, scope_name)
			VALUES (?, 'AA', ?, ?, 0, 5, 1, '')`, id, fmt.Sprintf("old%d", id), pgsISO(-time.Duration(id/2)*time.Second))
		d.exec(t, `INSERT INTO observations (transmission_id, path_json, timestamp) VALUES (?, '["A1B2"]', ?)`, id, pgsEpoch(0))
	}
	aggs := requireSame(t, d, "audit", func(db *DB) (map[string]*scopeAuditTargetAgg, error) {
		return NewPacketStore(db, &PacketStoreConfig{}).ScopeAuditForwarding(pgsISO(-time.Hour), []string{pgsNodeA})
	})
	a := aggs[pgsNodeA]
	if a == nil || a.unmatchedPackets != int64(n) || len(a.unmatchedTxIDs) != scopeVerifyMaxPacketsPerTarget {
		t.Fatalf("got %+v", a)
	}
	if low := slices.Min(a.unmatchedTxIDs); low < int64(n-scopeVerifyMaxPacketsPerTarget) {
		t.Errorf("kept transmission %d, which is not among the %d oldest", low, scopeVerifyMaxPacketsPerTarget)
	}
}
