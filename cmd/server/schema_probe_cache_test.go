package main

import (
	"context"
	"database/sql"
	"testing"

	"github.com/meshcore-analyzer/dbschema/pgschema"
	"github.com/meshcore-analyzer/dbx/dbxtest"
)

// The optional observers columns are asked for until all three are there, and
// not again after that. A column can still arrive after the server started.
func TestOptionalObserverColsProbeUntilComplete(t *testing.T) {
	run := func(t *testing.T, conn *sql.DB, pg bool) {
		db := &DB{conn: conn, pg: pg, isV3: true}
		exec := func(q string) {
			t.Helper()
			if _, err := conn.Exec(q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		exec(`ALTER TABLE observers DROP COLUMN role`)

		if got := db.optionalObserverCols(); got != (observerOptionalCols{canRelay: true, canRelaySeen: true}) {
			t.Fatalf("without role: %+v", got)
		}
		if db.observerColsComplete.Load() {
			t.Fatal("an incomplete answer was remembered")
		}
		if _, err := db.GetObservers(); err != nil {
			t.Fatalf("GetObservers without role: %v", err)
		}

		exec(`ALTER TABLE observers ADD COLUMN role TEXT`)
		all := observerOptionalCols{canRelay: true, canRelaySeen: true, role: true}
		if got := db.optionalObserverCols(); got != all || !db.observerColsComplete.Load() {
			t.Fatalf("with role: %+v, remembered %v", got, db.observerColsComplete.Load())
		}

		// A probe would fail on the closed handle and read as "no columns".
		conn.Close()
		if got := db.optionalObserverCols(); got != all {
			t.Fatalf("asked again after the answer was complete: %+v", got)
		}
	}
	t.Run("sqlite", func(t *testing.T) {
		conn := setupTestDB(t).conn
		conn.Exec(`ALTER TABLE observers ADD COLUMN can_relay INTEGER`)
		conn.Exec(`ALTER TABLE observers ADD COLUMN can_relay_seen INTEGER`)
		conn.Exec(`ALTER TABLE observers ADD COLUMN role TEXT`)
		run(t, conn, false)
	})
	t.Run("postgres", func(t *testing.T) {
		conn := dbxtest.OpenPostgres(t)
		if err := pgschema.Apply(context.Background(), conn, t.Logf); err != nil {
			t.Fatal(err)
		}
		run(t, conn, true)
	})
}

// The radio tables are asked for until both exist, per database.
func TestRadioTableProbeUntilComplete(t *testing.T) {
	prev := radioTablesOn.Load()
	t.Cleanup(func() { radioTablesOn.Store(prev) })
	open := func() *sql.DB {
		conn, err := sql.Open("sqlite3", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		conn.SetMaxOpenConns(1)
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	conn := open()
	if radioTableExists(conn, "observer_radios") {
		t.Fatal("a missing table was reported")
	}
	if _, err := conn.Exec(`CREATE TABLE observer_radios (id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if !radioTableExists(conn, "observer_radios") || radioTableExists(conn, "observation_radios") {
		t.Fatal("only observer_radios exists")
	}
	if _, err := conn.Exec(`CREATE TABLE observation_radios (observation_id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if !radioTableExists(conn, "observation_radios") || radioTablesOn.Load() != conn {
		t.Fatal("the complete answer was not remembered")
	}
	if other := open(); radioTableExists(other, "observer_radios") {
		t.Fatal("the answer for one database was used for another")
	}
}
