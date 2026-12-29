package main

import "testing"

// The lower random_page_cost must reach the load query and must not stay on
// the pooled connection it ran on.
func TestQueryWindowLoadCostIsLocal(t *testing.T) {
	db, _ := newPostgresTestDB(t)
	db.conn.SetMaxOpenConns(1)
	const q, before = "SELECT current_setting('random_page_cost')", "7"
	if _, err := db.conn.Exec("SET random_page_cost = " + before); err != nil {
		t.Fatal(err)
	}
	var during, after string
	rows, end, err := db.queryWindowLoad(q)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		if err := rows.Scan(&during); err != nil {
			t.Fatal(err)
		}
	}
	rows.Close()
	end()
	if err := db.conn.QueryRow(q).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if during != "1.1" || after != before {
		t.Fatalf("random_page_cost before %s, during %s, after %s", before, during, after)
	}

	if _, _, err := db.queryWindowLoad("SELECT no_such_column"); err == nil {
		t.Fatal("a failing query returned no error")
	}
	if err := db.conn.QueryRow(q).Scan(&after); err != nil || after != before {
		t.Fatalf("after a failed query: random_page_cost %s, err %v", after, err)
	}
}
