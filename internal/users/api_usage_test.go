package users

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"
)

func addUsage(t *testing.T, st *Store, u []APIUsageDelta, v []APIVisitorDay, k []APIUnkeyed) {
	t.Helper()
	if err := st.AddAPIUsage(u, v, k); err != nil {
		t.Fatalf("AddAPIUsage: %v", err)
	}
}

func usageSince(t *testing.T, st *Store, kind, day string) []APIUsageDelta {
	t.Helper()
	got, err := st.APIUsageSince(kind, day)
	if err != nil {
		t.Fatalf("APIUsageSince: %v", err)
	}
	return got
}

func visitorDaysSince(t *testing.T, st *Store, day string) []APIVisitorDay {
	t.Helper()
	got, err := st.APIVisitorDaysSince(day)
	if err != nil {
		t.Fatalf("APIVisitorDaysSince: %v", err)
	}
	return got
}

func unkeyedSince(t *testing.T, st *Store, day string) []APIUnkeyed {
	t.Helper()
	got, _, err := st.APIUnkeyedSince(day, 100000)
	if err != nil {
		t.Fatalf("APIUnkeyedSince: %v", err)
	}
	return got
}

func TestAddAPIUsageAdds(t *testing.T) {
	st, _ := newTestStore(t)
	u := mustActiveUser(t, st, "pat@example.org")
	k := mustRequestKey(t, st, u.ID)
	const day = "2026-10-06"

	key := APIUsageDelta{Kind: "key", OwnerID: k.ID, Day: day, Requests: 2, Bytes: 10, Refused: 1}
	acc := APIUsageDelta{Kind: "account", OwnerID: u.ID, Day: day, Requests: 7, Bytes: 70}
	addUsage(t, st, []APIUsageDelta{key, acc},
		[]APIVisitorDay{{Day: day, Addresses: 5, Limited: 2, Refused: 3}},
		[]APIUnkeyed{{Day: day, Address: "192.0.2.1", UserAgent: "a", Requests: 1, Bytes: 4}})
	addUsage(t, st, []APIUsageDelta{key},
		[]APIVisitorDay{{Day: day, Addresses: 4, Limited: 3, Refused: 2}},
		[]APIUnkeyed{{Day: day, Address: "192.0.2.1", UserAgent: "a", Requests: 2, Bytes: 6}})

	want := APIUsageDelta{Kind: "key", OwnerID: k.ID, Day: day, Requests: 4, Bytes: 20, Refused: 2}
	if got := usageSince(t, st, "key", day); len(got) != 1 || got[0] != want {
		t.Fatalf("key usage: %+v; want %+v", got, want)
	}
	if got := usageSince(t, st, "account", day); len(got) != 1 || got[0] != acc {
		t.Fatalf("account usage: %+v", got)
	}
	if got := usageSince(t, st, "key", "2026-10-07"); len(got) != 0 {
		t.Fatalf("usage since a later day: %+v", got)
	}
	wantV := APIVisitorDay{Day: day, Addresses: 5, Limited: 3, Refused: 5}
	if got := visitorDaysSince(t, st, day); len(got) != 1 || got[0] != wantV {
		t.Fatalf("visitor day: %+v; want %+v", got, wantV)
	}
	wantU := APIUnkeyed{Address: "192.0.2.1", UserAgent: "a", Requests: 3, Bytes: 10}
	if got := unkeyedSince(t, st, day); len(got) != 1 || got[0] != wantU {
		t.Fatalf("unkeyed: %+v; want %+v", got, wantU)
	}
}

// A count buffered before its owner was deleted must not come back with the
// next flush.
func TestAddAPIUsageSkipsRemovedOwners(t *testing.T) {
	st, _ := newTestStore(t)
	u := mustActiveUser(t, st, "pat@example.org")
	k := mustRequestKey(t, st, u.ID)
	if err := st.Delete(u.ID); err != nil {
		t.Fatal(err)
	}
	addUsage(t, st, []APIUsageDelta{
		{Kind: "key", OwnerID: k.ID, Day: "2026-10-06", Requests: 1},
		{Kind: "account", OwnerID: u.ID, Day: "2026-10-06", Requests: 1},
	}, nil, nil)
	if n := usageRows(t, st, "key", k.ID) + usageRows(t, st, "account", u.ID); n != 0 {
		t.Fatalf("%d usage rows for removed owners", n)
	}
}

func TestAPIUnkeyedSinceLimit(t *testing.T) {
	st, _ := newTestStore(t)
	row := func(day, address, agent string, n int64) APIUnkeyed {
		return APIUnkeyed{Day: day, Address: address, UserAgent: agent, Requests: n, Bytes: 10 * n}
	}
	addUsage(t, st, nil, nil, []APIUnkeyed{
		row("2026-10-04", "192.0.2.9", "old", 1000),
		row("2026-10-05", "192.0.2.1", "a", 5), row("2026-10-06", "192.0.2.1", "a", 4), // 9 in all
		row("2026-10-05", "192.0.2.2", "b", 8), row("2026-10-05", "192.0.2.3", "c", 7), row("2026-10-06", "192.0.2.4", "d", 1),
		row("2026-10-05", "", UnkeyedOther, 2), row("2026-10-05", "", UnkeyedExpiredPass, 50),
	})
	got, others, err := st.APIUnkeyedSince("2026-10-05", 2)
	if err != nil {
		t.Fatal(err)
	}
	// The summing rows are outside the limit.
	want := []APIUnkeyed{row("", "", UnkeyedExpiredPass, 50), row("", "192.0.2.1", "a", 9), row("", "192.0.2.2", "b", 8), row("", "", UnkeyedOther, 2)}
	if !slices.Equal(got, want) || others != (APIUnkeyedOthers{Clients: 2, Requests: 8, Bytes: 80}) {
		t.Errorf("got %+v and %+v", got, others)
	}
	got, others, err = st.APIUnkeyedSince("2026-10-05", 4)
	if err != nil || len(got) != 6 || others != (APIUnkeyedOthers{}) {
		t.Errorf("all fit: %+v and %+v, %v", got, others, err)
	}
}

func TestAPIUsageOfUser(t *testing.T) {
	st, _ := newTestStore(t)
	pat := mustActiveUser(t, st, "pat@example.org")
	sam := mustActiveUser(t, st, "sam@example.org")
	pk, sk := mustRequestKey(t, st, pat.ID), mustRequestKey(t, st, sam.ID)
	var all []APIUsageDelta
	for _, day := range []string{"2026-10-05", "2026-10-06", "2026-10-07"} {
		for _, k := range []*APIKey{pk, sk} {
			all = append(all, APIUsageDelta{Kind: "key", OwnerID: k.ID, Day: day, Requests: k.ID},
				APIUsageDelta{Kind: "account", OwnerID: k.UserID, Day: day, Requests: 100 + k.UserID})
		}
	}
	addUsage(t, st, all, nil, nil)
	got, err := st.APIUsageOfUser(pat.ID, "2026-10-06")
	if err != nil {
		t.Fatal(err)
	}
	want := []APIUsageDelta{
		{Kind: "account", OwnerID: pat.ID, Day: "2026-10-06", Requests: 100 + pat.ID},
		{Kind: "key", OwnerID: pk.ID, Day: "2026-10-06", Requests: pk.ID},
		{Kind: "account", OwnerID: pat.ID, Day: "2026-10-07", Requests: 100 + pat.ID},
		{Kind: "key", OwnerID: pk.ID, Day: "2026-10-07", Requests: pk.ID},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("usage = %+v; want %+v", got, want)
	}
}

func TestTopAPIAccounts(t *testing.T) {
	st, _ := newTestStore(t)
	var usage []APIUsageDelta
	var ids []int64
	for i, name := range []string{"pat", "sam", "kim"} {
		u := mustActiveUser(t, st, name+"@example.org")
		ids = append(ids, u.ID)
		for _, day := range []string{"2026-10-05", "2026-10-06", "2026-10-07"} {
			usage = append(usage, APIUsageDelta{Kind: "account", OwnerID: u.ID, Day: day, Requests: int64(i), Bytes: 10, Refused: 1})
		}
	}
	k := mustRequestKey(t, st, ids[0])
	usage = append(usage, APIUsageDelta{Kind: "key", OwnerID: k.ID, Day: "2026-10-06", Requests: 1000})
	addUsage(t, st, usage, nil, nil)
	got, err := st.TopAPIAccounts("2026-10-06", 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []APIAccountUse{
		{UserID: ids[2], Requests: 4, Bytes: 20, Refused: 2, LastDay: "2026-10-07"},
		{UserID: ids[1], Requests: 2, Bytes: 20, Refused: 2, LastDay: "2026-10-07"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("accounts = %+v; want %+v", got, want)
	}
}

func TestAddAPIUsageIsOneTransaction(t *testing.T) {
	st, _ := newTestStore(t)
	u := mustActiveUser(t, st, "pat@example.org")
	const day = "2026-10-06"
	err := st.AddAPIUsage(
		[]APIUsageDelta{{Kind: "account", OwnerID: u.ID, Day: day, Requests: 1}, {Kind: "other", OwnerID: u.ID, Day: day}},
		[]APIVisitorDay{{Day: day, Addresses: 1}}, nil)
	if err == nil {
		t.Fatal("unknown kind accepted")
	}
	if a, v := usageSince(t, st, "account", day), visitorDaysSince(t, st, day); len(a)+len(v) != 0 {
		t.Fatalf("partial write: %+v %+v", a, v)
	}
}

func TestUnkeyedRowCap(t *testing.T) {
	st, _ := newTestStore(t)
	const day = "2026-10-06"
	var batch []APIUnkeyed
	for i := 0; i < 600; i++ {
		batch = append(batch, APIUnkeyed{Day: day, Address: fmt.Sprintf("a%03d", i), UserAgent: "ua", Requests: 1, Bytes: 2})
	}
	// Two flushes: the cap counts the stored rows too. A known address keeps
	// its own row after the cap is reached.
	addUsage(t, st, nil, nil, batch[:300])
	addUsage(t, st, nil, nil, batch[300:])
	addUsage(t, st, nil, nil, []APIUnkeyed{batch[0], {Day: day, Address: "late", UserAgent: "ua", Requests: 1, Bytes: 2}})

	got := unkeyedSince(t, st, day)
	if len(got) != 501 {
		t.Fatalf("%d rows; want 501", len(got))
	}
	var requests, bytes int64
	for _, r := range got {
		requests += r.Requests
		bytes += r.Bytes
	}
	if requests != 602 || bytes != 1204 {
		t.Fatalf("requests %d, bytes %d; want 602, 1204", requests, bytes)
	}
	// Most requests first.
	if got[0].Address != "" || got[0].UserAgent != "other" || got[0].Requests != 101 {
		t.Fatalf("first row: %+v", got[0])
	}
	if got[1].Address != "a000" || got[1].Requests != 2 {
		t.Fatalf("second row: %+v", got[1])
	}

	// The cap is per day.
	addUsage(t, st, nil, nil, []APIUnkeyed{{Day: "2026-10-07", Address: "late", UserAgent: "ua", Requests: 1}})
	if got := unkeyedSince(t, st, "2026-10-07"); len(got) != 1 || got[0].Address != "late" {
		t.Fatalf("next day: %+v", got)
	}
}

// One address that changes its user agent takes at most 11 rows of a day.
func TestUnkeyedAgentsPerAddress(t *testing.T) {
	st, _ := newTestStore(t)
	const day = "2026-10-06"
	client := func(address, agent string) APIUnkeyed {
		return APIUnkeyed{Day: day, Address: address, UserAgent: agent, Requests: 1, Bytes: 2}
	}
	// Rows stored before there was a limit per address.
	for i := range 12 {
		if _, err := st.db.Exec(`INSERT INTO api_unkeyed_usage VALUES (?, '192.0.2.1', ?, 1, 2)`, day, fmt.Sprint("old", i)); err != nil {
			t.Fatal(err)
		}
	}
	var batch []APIUnkeyed
	for i := range 600 {
		batch = append(batch, client("192.0.2.1", fmt.Sprint("new", i)), client("192.0.2.2", fmt.Sprint("bot", i)))
	}
	batch = append(batch, client("192.0.2.1", "old3"), client("192.0.2.2", UnkeyedAgents), client("192.0.2.3", "curl/8"))
	for i := range 20 { // clients that cannot be told apart by address
		batch = append(batch, client("", fmt.Sprint("ua", i)))
	}
	addUsage(t, st, nil, nil, batch[:700])
	addUsage(t, st, nil, nil, batch[700:])

	rows, sums, total := map[string]int{}, map[string]int64{}, int64(0)
	for _, u := range unkeyedSince(t, st, day) {
		rows[u.Address]++
		total += u.Requests
		if u.UserAgent == UnkeyedAgents {
			sums[u.Address] = u.Requests
		}
		if u.UserAgent == "old3" && u.Requests != 2 {
			t.Errorf("a known user agent has %d requests; want 2", u.Requests)
		}
	}
	if want := map[string]int{"192.0.2.1": 13, "192.0.2.2": 11, "192.0.2.3": 1, "": 20}; !maps.Equal(rows, want) {
		t.Errorf("rows per address = %v; want %v", rows, want)
	}
	if want := map[string]int64{"192.0.2.1": 600, "192.0.2.2": 591}; !maps.Equal(sums, want) {
		t.Errorf("sums = %v; want %v", sums, want)
	}
	if total != 12+1200+3+20 {
		t.Errorf("%d requests in all", total)
	}
}

func TestPruneAPIUsage(t *testing.T) {
	st, _ := newTestStore(t)
	u := mustActiveUser(t, st, "pat@example.org")
	k := mustRequestKey(t, st, u.ID)
	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	day := func(ago int) string { return now.AddDate(0, 0, -ago).Format("2006-01-02") }

	for _, ago := range []int{30, 31, 400, 401} {
		addUsage(t, st, []APIUsageDelta{
			{Kind: "key", OwnerID: k.ID, Day: day(ago), Requests: 1},
			{Kind: "account", OwnerID: u.ID, Day: day(ago), Requests: 1},
		}, []APIVisitorDay{{Day: day(ago), Addresses: 1}},
			[]APIUnkeyed{{Day: day(ago), Address: day(ago), UserAgent: "ua", Requests: 1}})
	}
	if err := st.PruneAPIUsage(now); err != nil {
		t.Fatal(err)
	}
	all := day(1000)
	if got := usageSince(t, st, "key", all); len(got) != 3 || got[0].Day != day(400) {
		t.Errorf("key usage: %+v", got)
	}
	if got := usageSince(t, st, "account", all); len(got) != 1 || got[0].Day != day(30) {
		t.Errorf("account usage: %+v", got)
	}
	if got := visitorDaysSince(t, st, all); len(got) != 1 || got[0].Day != day(30) {
		t.Errorf("visitor days: %+v", got)
	}
	if got := unkeyedSince(t, st, all); len(got) != 1 || got[0].Address != day(30) {
		t.Errorf("unkeyed: %+v", got)
	}
}

// The summing rows fit in a day that already has its 500 clients, and take
// no place of a client.
func TestUnkeyedSummingRowsOutsideTheCap(t *testing.T) {
	st, _ := newTestStore(t)
	const day = "2026-10-06"
	expired := APIUnkeyed{Day: day, UserAgent: "expired visitor pass", Requests: 1}
	other := APIUnkeyed{Day: day, UserAgent: "other", Requests: 1}
	rows := []APIUnkeyed{expired, other}
	for i := range 500 {
		rows = append(rows, APIUnkeyed{Day: day, Address: fmt.Sprint("a", i), UserAgent: "ua", Requests: 1})
	}
	addUsage(t, st, nil, nil, rows)
	addUsage(t, st, nil, nil, []APIUnkeyed{expired})
	got := unkeyedSince(t, st, day)
	if len(got) != 502 || got[0].UserAgent != "expired visitor pass" || got[0].Requests != 2 {
		t.Fatalf("%d rows, first %+v", len(got), got[0])
	}
}
