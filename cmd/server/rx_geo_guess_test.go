package main

import (
	"context"
	"testing"
	"time"
)

// Rows an older fork ingestor wrote with src 'geo' carry a full pubkey picked
// by distance for a 1-byte hop. They must not count as a certain reception of
// that node anywhere a node is named or counted.
func TestGeoGuessRowsNameNoNode(t *testing.T) {
	db := seedCoverageDB(t)
	pk := "aabbccddeeff00112233"
	insNode(t, db, pk, "repeater")
	at := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	mustExecDB(t, db, `INSERT INTO client_receptions (rx_pubkey,heard_key,heard_keylen,snr,lat,lon,rx_at,ingested_at,src)
		VALUES ('compA','`+pk+`',10,-6,51.05,3.72,'`+at+`','t','geo')`)
	mustExecDB(t, db, `INSERT INTO client_receptions (rx_pubkey,heard_key,heard_keylen,snr,lat,lon,rx_at,ingested_at,src)
		VALUES ('compB','aabbcc',3,-7,51.06,3.73,'`+at+`','t','rxlog')`)
	srv := &Server{db: db, store: NewPacketStore(db, nil), cfg: &Config{ClientRxCoverage: &ClientRxCoverageConfig{Enabled: true}}}
	box := bbox{MinLat: 50, MinLon: 3, MaxLat: 52, MaxLon: 4}

	rows, err := srv.queryCoverageRows(srv.certainHeardKeys(pk), "", box)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].HeardKey != "aabbcc" {
		t.Fatalf("node coverage rows = %+v, want only the rxlog row", rows)
	}
	if c, cl := srv.mobileRxStats(srv.certainHeardKeys(pk), ""); c != 1 || cl != 1 {
		t.Fatalf("mobileRxStats = %d/%d, want 1/1 (geo row left out)", c, cl)
	}
	if sum := srv.mobileReceptionsSummary(pk, "", nil, nil); sum == nil || sum.Receptions != 1 {
		t.Fatalf("mobileReceptionsSummary = %+v, want count 1", sum)
	}
	all, err := srv.queryCoverageFiltered("", "", nil, 0, box)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("coverage map rows = %d, want 1 (geo row left out)", len(all))
	}
	obs, err := srv.rxLeaderboard(context.Background(), 7, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range obs {
		if o.Pubkey == "compa" || o.Pubkey == "compA" {
			t.Fatalf("leaderboard lists a companion whose only reception is a geo guess: %+v", o)
		}
	}
}
