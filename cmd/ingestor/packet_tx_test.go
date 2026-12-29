package main

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/meshcore-analyzer/dbschema"
	"github.com/meshcore-analyzer/dbx"
)

func packetForTx(hash string) *PacketData {
	return &PacketData{
		RawHex: "0A00D69F", Hash: hash, Timestamp: "2026-03-25T00:00:00Z", ObserverID: "obs1",
		RouteType: 2, PayloadType: 2, PathJSON: "[]", DecodedJSON: `{"type":"TXT_MSG"}`, RxRadioID: "radio-a",
	}
}

func rowCount(t *testing.T, s *Store, table string) (n int) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A statement whose error is non-fatal still costs only itself. On Postgres it
// aborts the packet's transaction, so the packet is stored without one.
func TestPacketSurvivesNonFatalStatementError(t *testing.T) {
	onBothStores(t, func(t *testing.T, s *Store) {
		if err := s.UpsertObserver("obs1", "Observer 1", "", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`DROP TABLE observation_radios`); err != nil {
			t.Fatal(err)
		}
		isNew, err := s.InsertTransmission(packetForTx("hash-a"))
		if err != nil || !isNew {
			t.Fatalf("isNew=%v err=%v", isNew, err)
		}
		if tx, obs := rowCount(t, s, "transmissions"), rowCount(t, s, "observations"); tx != 1 || obs != 1 {
			t.Fatalf("%d transmissions, %d observations, want 1 and 1", tx, obs)
		}
		if tx, obs := s.Stats.TransmissionsInserted.Load(), s.Stats.ObservationsInserted.Load(); tx != 1 || obs != 1 {
			t.Fatalf("counted %d transmissions, %d observations, want 1 and 1", tx, obs)
		}
		if n := s.Stats.WriteErrors.Load(); n != 1 {
			t.Fatalf("counted %d write errors, want 1", n)
		}
		if s.packetTx != nil {
			t.Fatal("the packet transaction is still set")
		}
	})
}

// A packet that is refused leaves nothing behind, and the next one is stored.
func TestRefusedPacketLeavesNothing(t *testing.T) {
	onBothStores(t, func(t *testing.T, s *Store) {
		if _, err := s.db.Exec(`ALTER TABLE transmissions RENAME TO transmissions_away`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.InsertTransmission(packetForTx("hash-a")); err == nil {
			t.Fatal("no error without a transmissions table")
		}
		if _, err := s.db.Exec(`ALTER TABLE transmissions_away RENAME TO transmissions`); err != nil {
			t.Fatal(err)
		}
		if isNew, err := s.InsertTransmission(packetForTx("hash-a")); err != nil || !isNew {
			t.Fatalf("after the refusal: isNew=%v err=%v", isNew, err)
		}
		if tx, obs := rowCount(t, s, "transmissions"), rowCount(t, s, "observations"); tx != 1 || obs != 1 {
			t.Fatalf("%d transmissions, %d observations, want 1 and 1", tx, obs)
		}
	})
}

// A panic while a packet is stored, which the message handler recovers, costs
// that packet and not the ones after it.
func TestPanicWhileStoringAPacketDoesNotStopIngest(t *testing.T) {
	onBothStores(t, func(t *testing.T, s *Store) {
		s.stmtHook = func(st *sql.Stmt) *sql.Stmt {
			if st == s.stmtInsertObservation {
				panic("test")
			}
			return nil
		}
		func() {
			defer func() {
				if recover() == nil {
					t.Error("the hook did not panic")
				}
			}()
			s.InsertTransmission(packetForTx("hash-a")) //nolint:errcheck // panics
		}()
		s.stmtHook = nil

		done := make(chan error, 1)
		go func() {
			_, err := s.InsertTransmission(packetForTx("hash-b"))
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the packet after the panic is still waiting after 10 s")
		}
		if tx, obs := rowCount(t, s, "transmissions"), rowCount(t, s, "observations"); tx != 1 || obs != 1 {
			t.Fatalf("%d transmissions, %d observations, want 1 and 1", tx, obs)
		}
	})
}

// On SQLite a packet waits for another process that is writing, also when its
// first statement is a read.
func TestPacketWaitsForAnotherWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "meshcore.db")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.WaitForAsyncMigrations()
	if err := s.UpsertObserver("obs1", "Observer 1", "", nil); err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("sqlite3", dbschema.WriterDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })

	// The first round stores a new transmission, the second an observation of it.
	for i, observer := range []string{"obs1", "obs2"} {
		if err := s.UpsertObserver(observer, observer, "", nil); err != nil {
			t.Fatal(err)
		}
		tx, err := other.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`UPDATE nodes SET name = name`); err != nil {
			t.Fatal(err)
		}
		released := make(chan error, 1)
		time.AfterFunc(500*time.Millisecond, func() { released <- tx.Commit() })
		p := packetForTx("hash-a")
		p.ObserverID = observer
		if _, err := s.InsertTransmission(p); err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		if err := <-released; err != nil {
			t.Fatal(err)
		}
		if tx, obs := rowCount(t, s, "transmissions"), rowCount(t, s, "observations"); tx != 1 || obs != i+1 {
			t.Fatalf("round %d: %d transmissions, %d observations, want 1 and %d", i, tx, obs, i+1)
		}
	}
}

// A connection lost at COMMIT leaves open whether the packet is stored. The
// call says whether it would be new, and the retry counts what it writes once.
func TestConnectionLostAtCommit(t *testing.T) {
	s := openPostgresTestStore(t, filepath.Join(t.TempDir(), "meshcore.db"))
	if err := s.UpsertObserver("obs1", "Observer 1", "", nil); err != nil {
		t.Fatal(err)
	}
	const relay = "aa11223344556677889900aabbccddeeff00112233445566778899aabbccddee"
	seedRelayNode(t, s, relay, "Relay", "2026-03-01T00:00:00Z")
	if err := s.RefreshPrefixIndex(); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE SEQUENCE commits`,
		`CREATE FUNCTION end_first_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			IF nextval('commits') = 1 THEN PERFORM pg_terminate_backend(pg_backend_pid()); PERFORM pg_sleep(1); END IF;
			RETURN NULL; END $$`,
		`CREATE CONSTRAINT TRIGGER end_first_commit AFTER INSERT ON transmissions
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION end_first_commit()`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	p := &PacketData{Hash: "hash-a", RouteType: 1, PayloadType: 3, RawHex: "0d41aa1111223344", PathJSON: `["aa11"]`,
		ObserverID: "obs1", Timestamp: "2026-03-25T00:00:00Z"}
	isNew, err := s.InsertTransmission(p)
	if !dbx.IsTransientConnError(err) || !isNew {
		t.Fatalf("at the lost commit: isNew=%v err=%v", isNew, err)
	}
	if n := s.Stats.RelayTouches.Load(); n != 0 {
		t.Fatalf("counted %d relay touches before anything was stored", n)
	}
	if isNew, err = s.InsertTransmission(p); err != nil || !isNew {
		t.Fatalf("the retry: isNew=%v err=%v", isNew, err)
	}
	if n := s.Stats.RelayTouches.Load(); n != 1 {
		t.Fatalf("counted %d relay touches, want 1", n)
	}
}

// The rows of one packet come from one transaction.
func TestPacketRowsShareOneTransaction(t *testing.T) {
	s := openPostgresTestStore(t, filepath.Join(t.TempDir(), "meshcore.db"))
	if err := s.UpsertObserver("obs1", "Observer 1", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertTransmission(packetForTx("hash-a")); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(DISTINCT x) FROM (
		SELECT xmin::text AS x FROM transmissions UNION ALL SELECT xmin::text FROM observations
		UNION ALL SELECT xmin::text FROM observation_radios UNION ALL SELECT xmin::text FROM observers) AS rows`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("one packet was written by %d transactions", n)
	}
}
