package users

import (
	"database/sql"
	"errors"
	"time"
)

// Usage counters of API access. Days are UTC, YYYY-MM-DD.

const (
	apiDayFormat = "2006-01-02"
	// Days of history PruneAPIUsage keeps.
	apiKeyUsageDays = 400
	apiUsageDays    = 30
	// maxUnkeyedRows bounds the clients in api_unkeyed_usage per day. Further
	// ones are summed in the row UnkeyedOther.
	maxUnkeyedRows = 500
	// maxUnkeyedAgents bounds the user agents of one address in it per day.
	// Further ones are summed in the row UnkeyedAgents of that address.
	maxUnkeyedAgents = 10
)

// UnkeyedAgents is the user agent of the row that sums the others of one
// address. Unlike the rows below it has an address and counts as a client.
const UnkeyedAgents = "other user agents"

// User agents of the rows in api_unkeyed_usage that sum many clients. Their
// address is "" and they do not count toward maxUnkeyedRows.
const (
	UnkeyedOther       = "other"                // clients above the limit
	UnkeyedExpiredPass = "expired visitor pass" // requests with such a pass
)

// UnkeyedSum reports whether address and agent are those of a summing row.
func UnkeyedSum(address, agent string) bool {
	return address == "" && (agent == UnkeyedOther || agent == UnkeyedExpiredPass)
}

// APIUsageDelta is the use of one key or account on one day.
type APIUsageDelta struct {
	Kind     string // "key" or "account"
	OwnerID  int64  // key id or user id
	Day      string
	Requests int64
	Bytes    int64
	Refused  int64
}

// APIVisitorDay sums the visitors of one day.
type APIVisitorDay struct {
	Day       string
	Addresses int64
	Limited   int64
	Refused   int64
}

// APIUnkeyed is the use of one client without access.
type APIUnkeyed struct {
	Day       string
	Address   string
	UserAgent string
	Requests  int64
	Bytes     int64
}

// APIUnkeyedOthers sums the clients without access that are not listed.
type APIUnkeyedOthers struct {
	Clients  int64
	Requests int64
	Bytes    int64
}

// AddAPIUsage stores what was counted since the previous call, in one
// transaction. u and k are increments, as is APIVisitorDay.Refused; Addresses
// and Limited are running totals of the day, so the highest value is kept.
// Counts of a removed key or account are dropped.
func (s *Store) AddAPIUsage(u []APIUsageDelta, v []APIVisitorDay, k []APIUnkeyed) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, d := range u {
		if _, err := tx.Exec(`INSERT INTO api_usage (kind, owner_id, day, requests, bytes, refused)
			SELECT ?1, ?2, ?3, ?4, ?5, ?6
			WHERE NOT (?1 = 'key' AND NOT EXISTS (SELECT 1 FROM api_keys WHERE id = ?2))
			  AND NOT (?1 = 'account' AND NOT EXISTS (SELECT 1 FROM users WHERE id = ?2))
			ON CONFLICT (kind, owner_id, day) DO UPDATE SET requests = requests + excluded.requests,
				bytes = bytes + excluded.bytes, refused = refused + excluded.refused`,
			d.Kind, d.OwnerID, d.Day, d.Requests, d.Bytes, d.Refused); err != nil {
			return err
		}
	}
	for _, d := range v {
		if _, err := tx.Exec(`INSERT INTO api_visitor_days (day, addresses, limited, refused) VALUES (?, ?, ?, ?)
			ON CONFLICT (day) DO UPDATE SET addresses = MAX(addresses, excluded.addresses),
				limited = MAX(limited, excluded.limited), refused = refused + excluded.refused`,
			d.Day, d.Addresses, d.Limited, d.Refused); err != nil {
			return err
		}
	}
	if err := addUnkeyedTx(tx, k); err != nil {
		return err
	}
	return tx.Commit()
}

func addUnkeyedTx(tx *sql.Tx, k []APIUnkeyed) error {
	c := unkeyedRows{tx: tx, clients: map[string]int{}, agents: map[[2]string]int{}}
	for _, d := range k {
		if err := c.place(&d); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO api_unkeyed_usage (day, address, user_agent, requests, bytes) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (day, address, user_agent) DO UPDATE SET requests = requests + excluded.requests,
				bytes = bytes + excluded.bytes`,
			d.Day, d.Address, d.UserAgent, d.Requests, d.Bytes); err != nil {
			return err
		}
	}
	return nil
}

// unkeyedRows counts the rows of api_unkeyed_usage while a batch is added.
type unkeyedRows struct {
	tx      *sql.Tx
	clients map[string]int    // per day, without the summing rows
	agents  map[[2]string]int // per day and address, without the row UnkeyedAgents
}

// place gives d the row it is counted in: its own, or a sum when it is new
// and there is no room.
func (c *unkeyedRows) place(d *APIUnkeyed) error {
	if UnkeyedSum(d.Address, d.UserAgent) {
		return nil
	}
	known, err := c.stored(d)
	if known || err != nil {
		return err
	}
	// Without an address the user agent is all that tells clients apart.
	if d.Address != "" && d.UserAgent != UnkeyedAgents {
		full, err := c.agentsFull(d)
		if err != nil {
			return err
		}
		if full {
			d.UserAgent = UnkeyedAgents
			if known, err = c.stored(d); known || err != nil {
				return err
			}
		}
	}
	n, ok := c.clients[d.Day]
	if !ok {
		if err := c.tx.QueryRow(`SELECT COUNT(*) FROM api_unkeyed_usage WHERE day = ? AND NOT (address = '' AND user_agent IN (?, ?))`,
			d.Day, UnkeyedOther, UnkeyedExpiredPass).Scan(&n); err != nil {
			return err
		}
	}
	c.clients[d.Day] = n
	if n >= maxUnkeyedRows {
		d.Address, d.UserAgent = "", UnkeyedOther
		return nil
	}
	c.clients[d.Day]++
	if d.UserAgent != UnkeyedAgents {
		c.agents[[2]string{d.Day, d.Address}]++
	}
	return nil
}

func (c *unkeyedRows) stored(d *APIUnkeyed) (bool, error) {
	var one int
	err := c.tx.QueryRow(`SELECT 1 FROM api_unkeyed_usage WHERE day = ? AND address = ? AND user_agent = ?`,
		d.Day, d.Address, d.UserAgent).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// agentsFull reports whether the address of d has its user agents of the day.
func (c *unkeyedRows) agentsFull(d *APIUnkeyed) (bool, error) {
	k := [2]string{d.Day, d.Address}
	n, ok := c.agents[k]
	if !ok {
		if err := c.tx.QueryRow(`SELECT COUNT(*) FROM api_unkeyed_usage WHERE day = ? AND address = ? AND user_agent <> ?`,
			d.Day, d.Address, UnkeyedAgents).Scan(&n); err != nil {
			return false, err
		}
		c.agents[k] = n
	}
	return n >= maxUnkeyedAgents, nil
}

// APIUsageSince returns the rows of kind from day on, oldest day first.
func (s *Store) APIUsageSince(kind, day string) ([]APIUsageDelta, error) {
	return s.queryAPIUsage(`kind = ? AND day >= ?`, kind, day)
}

// APIUsageOfUser returns the rows of the user's account and of their keys
// from day on, oldest day first.
func (s *Store) APIUsageOfUser(userID int64, day string) ([]APIUsageDelta, error) {
	return s.queryAPIUsage(`(kind = 'account' AND owner_id = ?1 OR
		kind = 'key' AND owner_id IN (SELECT id FROM api_keys WHERE user_id = ?1)) AND day >= ?2`, userID, day)
}

func (s *Store) queryAPIUsage(where string, args ...any) ([]APIUsageDelta, error) {
	rows, err := s.db.Query(`SELECT kind, owner_id, day, requests, bytes, refused FROM api_usage
		WHERE `+where+` ORDER BY day, kind, owner_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIUsageDelta
	for rows.Next() {
		var d APIUsageDelta
		if err := rows.Scan(&d.Kind, &d.OwnerID, &d.Day, &d.Requests, &d.Bytes, &d.Refused); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// APIAccountUse sums the use of one account over some days.
type APIAccountUse struct {
	UserID   int64
	Requests int64
	Bytes    int64
	Refused  int64
	LastDay  string
}

// TopAPIAccounts sums the use from day on per account and returns the max
// accounts with the most requests, most first.
func (s *Store) TopAPIAccounts(day string, max int) ([]APIAccountUse, error) {
	rows, err := s.db.Query(`SELECT owner_id, SUM(requests), SUM(bytes), SUM(refused), MAX(day) FROM api_usage
		WHERE kind = 'account' AND day >= ? GROUP BY owner_id ORDER BY 2 DESC, owner_id LIMIT ?`, day, max)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIAccountUse
	for rows.Next() {
		var u APIAccountUse
		if err := rows.Scan(&u.UserID, &u.Requests, &u.Bytes, &u.Refused, &u.LastDay); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// APIVisitorDaysSince returns the visitor days from day on, oldest first.
func (s *Store) APIVisitorDaysSince(day string) ([]APIVisitorDay, error) {
	rows, err := s.db.Query(`SELECT day, addresses, limited, refused FROM api_visitor_days WHERE day >= ? ORDER BY day`, day)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIVisitorDay
	for rows.Next() {
		var d APIVisitorDay
		if err := rows.Scan(&d.Day, &d.Addresses, &d.Limited, &d.Refused); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// APIUnkeyedSince sums the use from day on per address and user agent, most
// requests first. It lists at most max clients and sums the rest in others.
// The summing rows (UnkeyedSum) are always listed and are no clients in this
// count. Day is empty in the result.
func (s *Store) APIUnkeyedSince(day string, max int) (list []APIUnkeyed, others APIUnkeyedOthers, err error) {
	rows, err := s.db.Query(`WITH clients AS (
			SELECT address, user_agent, SUM(requests) AS requests, SUM(bytes) AS bytes,
				address = '' AND user_agent IN (?, ?) AS sums
			FROM api_unkeyed_usage WHERE day >= ? GROUP BY address, user_agent
		), ranked AS (
			SELECT *, NOT sums AND ROW_NUMBER() OVER (PARTITION BY sums ORDER BY requests DESC, address, user_agent) > ? AS rest FROM clients
		)
		SELECT rest, address, user_agent, requests, bytes, 1 FROM ranked WHERE NOT rest
		UNION ALL
		SELECT 1, '', '', SUM(requests), SUM(bytes), COUNT(*) FROM ranked WHERE rest HAVING COUNT(*) > 0
		ORDER BY 1, 4 DESC, 2, 3`, UnkeyedOther, UnkeyedExpiredPass, day, max)
	if err != nil {
		return nil, others, err
	}
	defer rows.Close()
	for rows.Next() {
		var d APIUnkeyed
		var rest bool
		var clients int64
		if err := rows.Scan(&rest, &d.Address, &d.UserAgent, &d.Requests, &d.Bytes, &clients); err != nil {
			return nil, others, err
		}
		if rest {
			others = APIUnkeyedOthers{Clients: clients, Requests: d.Requests, Bytes: d.Bytes}
		} else {
			list = append(list, d)
		}
	}
	return list, others, rows.Err()
}

// PruneAPIUsage deletes key usage older than 400 days and all other usage
// older than 30 days.
func (s *Store) PruneAPIUsage(now time.Time) error {
	keys := now.UTC().AddDate(0, 0, -apiKeyUsageDays).Format(apiDayFormat)
	rest := now.UTC().AddDate(0, 0, -apiUsageDays).Format(apiDayFormat)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM api_usage WHERE day < CASE kind WHEN 'key' THEN ? ELSE ? END`, keys, rest); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM api_visitor_days WHERE day < ?`, rest); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM api_unkeyed_usage WHERE day < ?`, rest); err != nil {
		return err
	}
	return tx.Commit()
}
