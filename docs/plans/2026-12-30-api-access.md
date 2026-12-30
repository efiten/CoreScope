# API Access Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Data routes and `/ws` answer only the site itself, logged-in users and holders of an approved API key, each within a daily and a per-minute limit.

**Architecture:** One mux middleware (`accessGate`) classifies every `/api/` request and WebSocket upgrade, checks limits in memory and either serves, counts or refuses. Keys, usage and the signing secret live in `users.db` behind `internal/users`, with their own migration list. The frontend renews the visitor pass inside `CSApi.fetch`, so pages need no changes.

**Tech Stack:** Go (gorilla/mux, gorilla/websocket, SQLite through `internal/users`), vanilla JS, Playwright. No new dependencies.

**Spec:** `docs/specs/2026-12-30-api-access-design.md`. Read it with this plan.

This file stays on the fork. Leave it out of upstream PRs.

## Global Constraints

- `apiAccess.mode` is `off` (default), `observe` or `enforce`. With `off` there are no checks, no cookie, no new routes and no UI: existing tests pass unchanged.
- Defaults: visitor 1000/day, 120/min, burst 240. Account 20000/day, 300/min, burst 300. Key form 5000/day, 60/min, burst 60.
- Cookie `cs_visitor`: 24 hours, HttpOnly, `Secure` = `set.secureCookie`, SameSite=Lax. Keys start with `csk_`.
- Per user at most 3 pending requests and 5 approved keys.
- Codes: `visitor_pass_required`, `api_key_required`, `api_key_invalid` (401); `daily_limit`, `rate_limit` (429 with `Retry-After`).
- A device token never opens a data route. An invalid key never falls back to a cookie.
- The client address is `clientIPRightmost` on `authService.ipr`. A forged leftmost `X-Forwarded-For` changes nothing.
- No database read per request for visitors and keys. Every map has a size limit.
- Every write to `users.db` goes through `internal/users`. No new `map[string]interface{}` in responses. Colors only through CSS variables. UI text in English. No raw `fetch` outside `api-base.js`.
- Public repo: no addresses, names of tool authors, or credentials in code, tests, docs or commits.
- Test first, one commit per task, `git add` with file names only.

Go tests need the cgo compiler on PATH. Run Go commands from the module directory (`internal/users` or `cmd/server`).

## Review Focus

1. A browser that sends no `Sec-Fetch-Site` (plain http on a LAN, older Safari) gets `api_key_required`: the site must still renew its pass and work. Test in Task 9.
2. A socket that is refused every 3 seconds must not use up the 30 renewals per hour of a whole household. Test in Task 9.
3. An auth proxy that adds its own `Authorization` header: visitors and logged-in users behind it must keep working. Test in Task 5.
4. A tab that hit the daily limit and stays open past midnight UTC must resume without a reload. Test in Task 9.
5. A key sent as `bearer csk_...` or with trailing whitespace must be accepted. Test in Task 5.

## File Structure

| File | Responsibility |
|---|---|
| `internal/users/api_schema.go` | own migration list, signing secret |
| `internal/users/api_keys.go` | key requests, decisions, tokens |
| `internal/users/api_usage.go` | usage per day, pruning |
| `cmd/server/api_access_config.go` | config block to settings |
| `cmd/server/visitor_pass.go` | sign, verify, cookie, renewal route |
| `cmd/server/api_access.go` | caller classes, open routes, middleware, refusals |
| `cmd/server/api_access_limits.go` | day counters, burst limiters, key and session caches |
| `cmd/server/api_access_usage.go` | usage buffer and flush |
| `cmd/server/api_key_handlers.go`, `api_key_mail.go` | account and admin routes, mails |
| `public/api-base.js` | renewal, limit state |
| `public/api-limit.js`, `api-terms.js`, `api-keys.js`, `admin-api.js` | banner, terms page, account section, admin tab |

---

## Milestone 1: storage

### Task 1: Separate schema and signing secret

**Files:** Create `internal/users/api_schema.go`, `internal/users/api_schema_test.go`. Modify `internal/users/schema.go` (`migrate`), `internal/users/store.go` (`Open`).

**Interfaces:**
- Produces: `func (s *Store) migrateList(versionTable string, list [][]string) error`, used by `migrate()` with `schema_version` and by `Open` with `api_access_schema`; `func (s *Store) ServerSecret(name string) ([]byte, error)`: 32 random bytes, created once.

- [ ] **Step 1: Write the failing tests**
  - `TestAPISchemaLeavesUsersVersionAlone`: after `Open`, `SchemaVersion()` equals `len(migrations)`, and `SELECT version FROM api_access_schema` equals `len(apiMigrations)`.
  - `TestAPISchemaOnExistingDatabase`: open, drop the four new tables and `api_access_schema`, reopen: the tables exist and an existing user is still there.
  - `TestAPISchemaNewerRefused`: set the version in `api_access_schema` to 99: `Open` returns an error that contains `api_access_schema`.
  - `TestServerSecretStable`: 32 bytes, the same after reopening, different for another name.
- [ ] **Step 2: Run them.** `go test -run 'APISchema|ServerSecret' ./...` Expected: FAIL, undefined.
- [ ] **Step 3: Implement.** Move the loop of `migrate()` into `migrateList` and keep its existing error texts for `schema_version`. `apiMigrations` v1, every statement with `IF NOT EXISTS`:

```sql
CREATE TABLE api_keys (id INTEGER PRIMARY KEY,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name TEXT NOT NULL, url TEXT NOT NULL DEFAULT '', purpose TEXT NOT NULL,
  expected_per_day INTEGER NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('pending','approved','rejected','revoked')),
  note TEXT NOT NULL DEFAULT '', token_hash TEXT UNIQUE, prefix TEXT NOT NULL DEFAULT '',
  per_day INTEGER NOT NULL DEFAULT 0, per_minute INTEGER NOT NULL DEFAULT 0,
  burst INTEGER NOT NULL DEFAULT 0, live_feed INTEGER NOT NULL DEFAULT 0,
  terms_hash TEXT NOT NULL, terms_at INTEGER NOT NULL, created_at INTEGER NOT NULL,
  decided_at INTEGER, reviewer_id INTEGER REFERENCES users(id) ON DELETE SET NULL);
CREATE INDEX api_keys_user ON api_keys(user_id);
CREATE TABLE api_usage (kind TEXT NOT NULL CHECK (kind IN ('key','account')),
  owner_id INTEGER NOT NULL, day TEXT NOT NULL, requests INTEGER NOT NULL,
  bytes INTEGER NOT NULL, refused INTEGER NOT NULL, PRIMARY KEY (kind, owner_id, day));
CREATE TABLE api_visitor_days (day TEXT PRIMARY KEY, addresses INTEGER NOT NULL,
  limited INTEGER NOT NULL, refused INTEGER NOT NULL);
CREATE TABLE api_unkeyed_usage (day TEXT NOT NULL, address TEXT NOT NULL, user_agent TEXT NOT NULL,
  requests INTEGER NOT NULL, bytes INTEGER NOT NULL, PRIMARY KEY (day, address, user_agent));
CREATE TABLE server_secrets (name TEXT PRIMARY KEY, secret BLOB NOT NULL);
```

- [ ] **Step 4: Run all of the module.** `go test ./...` Expected: PASS, including the existing schema tests.
- [ ] **Step 5: Commit** `feat(users): separate schema for API access`

### Task 2: API key store

**Files:** Create `internal/users/api_keys.go`, `internal/users/api_keys_test.go`.

**Interfaces:**
- Produces:

```go
type APIKeyStatus string // APIKeyPending, APIKeyApproved, APIKeyRejected, APIKeyRevoked
type APIKeyRequest struct { Name, URL, Purpose string; ExpectedPerDay int; TermsHash string }
type APIKeyLimits struct { PerDay, PerMinute, Burst int; LiveFeed bool }
type APIKey struct { ID, UserID int64; APIKeyRequest; APIKeyLimits; Status APIKeyStatus
    Note, Prefix, TokenHash string; TermsAt, CreatedAt time.Time; DecidedAt *time.Time; ReviewerID *int64 }
const APIKeyTokenPrefix = "csk_"
var ErrAPIKeyPendingLimit, ErrAPIKeyActiveLimit, ErrAPIKeyTransition error
func (s *Store) RequestAPIKey(userID int64, r APIKeyRequest) (*APIKey, error)
func (s *Store) ApproveAPIKey(id, reviewer int64, l APIKeyLimits, note string) (*APIKey, error)
func (s *Store) SetAPIKeyLimits(id int64, l APIKeyLimits, note string) (*APIKey, error)
func (s *Store) RejectAPIKey(id, reviewer int64, note string) (*APIKey, error)
func (s *Store) RevokeAPIKey(id, reviewer int64, note string) (*APIKey, error)
func (s *Store) IssueAPIKeyToken(userID, id int64) (raw string, k *APIKey, err error)
func (s *Store) DeleteAPIKey(userID, id int64) error
func (s *Store) APIKeysByUser(userID int64) ([]APIKey, error)
func (s *Store) AllAPIKeys() ([]APIKey, error)
func (s *Store) ActiveAPIKeys() ([]APIKey, error) // approved, with a token, owner active
```

- [ ] **Step 1: Write the failing tests**
  - `TestAPIKeyLifecycle`: request is `pending`. A token before approval gives `ErrAPIKeyTransition`. After approval `IssueAPIKeyToken` returns a raw value that starts with `csk_`, `TokenHash == HashToken(raw)`, and `Prefix == raw[:12]`. A second issue changes the hash. After revoke `ActiveAPIKeys` is empty.
  - `TestAPIKeyTransitions`, table: approve only from pending; reject only from pending; limits only when approved; revoke only when approved.
  - `TestAPIKeyCaps`: the 4th pending request gives `ErrAPIKeyPendingLimit`, approval of a 6th active key gives `ErrAPIKeyActiveLimit`.
  - `TestAPIKeyValidation`: empty name or purpose, name over 80 characters, purpose over 1000, URL without `http(s)://`, expected below 1 or above 10,000,000, and zero or negative limits give `*ValidationError`.
  - `TestAPIKeyOwnership`: another user's id gives `ErrNotFound` for token and delete.
  - `TestActiveAPIKeysFollowAccount`: disabling the owner empties the list, enabling restores it, deleting the owner removes the row.
- [ ] **Step 2: Run them.** `go test -run APIKey ./...` Expected: FAIL.
- [ ] **Step 3: Implement**, each state change in one transaction like `Decide` in `proposals.go`.
- [ ] **Step 4: Run them.** Expected: PASS.
- [ ] **Step 5: Commit** `feat(users): API key requests, approval and tokens`

### Task 3: Usage store

**Files:** Create `internal/users/api_usage.go`, `internal/users/api_usage_test.go`.

**Interfaces:**
- Produces:

```go
type APIUsageDelta struct { Kind string; OwnerID int64; Day string; Requests, Bytes, Refused int64 } // Kind "key" or "account"
type APIVisitorDay struct { Day string; Addresses, Limited, Refused int64 }
type APIUnkeyed struct { Day, Address, UserAgent string; Requests, Bytes int64 }
func (s *Store) AddAPIUsage(u []APIUsageDelta, v []APIVisitorDay, k []APIUnkeyed) error // one transaction
func (s *Store) APIUsageSince(kind, day string) ([]APIUsageDelta, error)
func (s *Store) APIVisitorDaysSince(day string) ([]APIVisitorDay, error)
func (s *Store) APIUnkeyedSince(day string) ([]APIUnkeyed, error) // summed per address and agent, most requests first
func (s *Store) PruneAPIUsage(now time.Time) error
```

- [ ] **Step 1: Write the failing tests**
  - `TestAddAPIUsageAdds`: two calls for one key and day sum up. For a visitor day `Addresses` and `Limited` keep the highest value and `Refused` sums, because the caller sends running totals for the first two.
  - `TestUnkeyedRowCap`: 600 different addresses on one day give 501 rows, one of them address `""` with agent `other`, and no request is lost.
  - `TestPruneAPIUsage`: keys kept 400 days, accounts, visitor days and unkeyed rows 30 days.
- [ ] **Step 2: Run them.** `go test -run 'APIUsage|Unkeyed' ./...` Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run the module.** `go test ./...` Expected: PASS.
- [ ] **Step 5: Commit** `feat(users): API usage per day`

---

## Milestone 2: the gate

### Task 4: Config and visitor pass

**Files:** Create `cmd/server/api_access_config.go`, `cmd/server/visitor_pass.go` and a `_test.go` for each. Modify `cmd/server/config.go` (`APIAccess *APIAccessConfig` with `json:"apiAccess,omitempty"`), `cmd/server/auth_service.go` (`access *apiAccess` on `authService`, built in `initUserManagement`), `cmd/server/auth_routes.go`, `cmd/server/main.go:407`, `config.example.json`.

**Interfaces:**
- Consumes: `ServerSecret("visitor-pass")`.
- Produces:

```go
type accessMode string // accessOff, accessObserve, accessEnforce
type apiAccessSettings struct { mode accessMode; noticeDate, terms, termsHash string
    openPaths map[string]bool; visitor, account accessLimits }
type accessLimits struct { perDay, perMinute, burst int }
func resolveAPIAccess(c *APIAccessConfig, userMgmtOn bool, readFile func(string) ([]byte, error)) (*apiAccessSettings, error) // nil when off
type visitorPasses struct { key []byte; now func() time.Time }
func (p *visitorPasses) issue() (value string, expires time.Time)
func (p *visitorPasses) verify(value string) (expires time.Time, ok bool)
func (s *Server) visitorPassPages(next http.Handler) http.Handler
type apiAccess struct { set *apiAccessSettings; passes *visitorPasses } // Tasks 5 to 7 add fields
```

- [ ] **Step 1: Write the failing tests**
  - `TestResolveAPIAccess`, table: absent and `off` give nil; an unknown mode, `observe` without user management, a missing or empty terms file, an open path without `/api/`, and a `noticeDate` that is not `YYYY-MM-DD` give an error; absent or zero limits give the defaults.
  - `TestVisitorPass`: verifies until 24 hours, not after; one changed byte, another key, an empty value and a 10 KB value fail without a panic.
  - `TestVisitorPassPages`: `GET /` with `Accept: text/html` sets `cs_visitor`; a valid pass younger than 12 hours is left alone and an older one replaced; `/app.js` and `/api/nodes` set nothing; with mode off nothing is set.
  - `TestVisitorPassRoute`: `POST /api/visitor-pass` gives 204 and the cookie; a foreign Origin gives 403; the 31st call within an hour from one address gives 429; with mode off the route does not exist.
- [ ] **Step 2: Run them.** `go test -run 'APIAccess|VisitorPass' .` Expected: FAIL.
- [ ] **Step 3: Implement.** Value: `base64url(16 random bytes + 8 bytes expiry) + "." + base64url(HMAC-SHA256)`, compared with `hmac.Equal`. `visitorPassPages` acts on GET when `Accept` contains `text/html` and the path has no extension or `.html`. Wrap `wsOrStatic(...)` in `main.go` with it.
- [ ] **Step 4: Run them.** Expected: PASS.
- [ ] **Step 5: Commit** `feat(server): API access config and visitor pass`

### Task 5: Classification and open routes

**Files:** Create `cmd/server/api_access.go`, `cmd/server/api_access_limits.go`, `cmd/server/api_access_test.go`. Modify `cmd/server/routes.go` (`r.Use(s.accessGate)` after `cdnDetectionMiddleware`), `cmd/server/auth_session.go` (`bearerScopesFor`), and the spec (add `/api/terms` to the open list: the page must load after a limit is reached).

**Interfaces:**
- Consumes: Task 2 `ActiveAPIKeys`, Task 4 `apiAccess`.
- Produces:

```go
type callerKind int // callerNone, callerOpen, callerOperator, callerKey, callerAccount, callerVisitor
type accessCaller struct { kind callerKind; id int64; address string; expires time.Time; key *accessKey }
type accessKey struct { users.APIKey; minute *rateLimiter }
func openRoute(r *http.Request, extra map[string]bool) bool
func (s *Server) classify(w http.ResponseWriter, r *http.Request) (accessCaller, string) // second value: refusal code or ""
func (s *Server) accessGate(next http.Handler) http.Handler
func callerFrom(ctx context.Context) accessCaller
func (a *apiAccess) reloadKeys() error        // swaps an atomic map hash -> *accessKey
func (a *apiAccess) dropAccount(userID int64) // forgets cached sessions
```

- [ ] **Step 1: Write the failing tests.** `TestClassify`, table against `GET /api/nodes` in `enforce`:

| Request | Result |
|---|---|
| nothing | 401 `api_key_required`, JSON with `error`, `code`, `docs` |
| nothing, `Sec-Fetch-Site: same-origin` | 401 `visitor_pass_required` |
| valid pass / expired pass | served / 401 |
| valid session | served |
| valid key; `bearer` in lower case; trailing space | served |
| revoked key plus a valid session cookie | 401 `api_key_invalid` |
| device token, any scope | 401 `api_key_required` |
| `Authorization: Basic x` or an unknown bearer, plus a valid pass | served |
| valid operator `X-API-Key` / wrong one | served / 401 |

  Also:
  - `TestAccessRouteWalk`: walk all registered routes like `lkGETRoutes`, every method. Without credentials each answers with an access code, or its template is in a literal list in the test that equals the spec's open list. A new route therefore fails until someone decides.
  - `TestOpenRouteIsExact`: `/api/healthzz`, `/api/accounts`, `/api/authx` and `/api/config/clientx` are not open. `/api/account` and `/api/account/export` are.
  - `TestDeviceTokenCatalog`: `GET /api/repeaters/info` is served with a repeater scope and refused with only `rx`.
  - `TestKeyChangesApplyAtOnce`: revoke plus `reloadKeys`, then the next request gives 401.
  - `TestSessionCacheDropped`: after disabling an account over the admin route, its next request gives 401.
  - `TestAccessOffChangesNothing`: with mode off all rows above are served.
- [ ] **Step 2: Run them.** `go test -run 'Classify|Access|OpenRoute|DeviceTokenCatalog|KeyChanges|SessionCache' .` Expected: FAIL.
- [ ] **Step 3: Implement.** Order: OPTIONS and open routes, operator key, `csk_` bearer (also when a session cookie is present), session, pass. Check paths under `/api/` and every request with `Upgrade: websocket`. Sessions: cache by `HashToken(cookie)` for 60 seconds, at most 10,000 entries, filled through `currentUser` so sliding expiry keeps working. Call `dropAccount` and `reloadKeys` where an account is disabled, enabled or deleted, and `dropAccount` where sessions are removed (`account_handlers.go`, `admin_users_handlers.go`, `auth_handlers.go`).
- [ ] **Step 4: Run the whole package.** `go test .` Expected: PASS.
- [ ] **Step 5: Commit** `feat(server): refuse data requests without a pass, login or key`

### Task 6: Limits, usage and observe mode

**Files:** Create `cmd/server/api_access_usage.go`, `cmd/server/api_access_usage_test.go`, `cmd/server/api_access_bench_test.go`. Modify `api_access.go`, `api_access_limits.go`, `auth_service.go` (janitor, close).

**Interfaces:**
- Consumes: Task 3 store functions, Task 5 `accessCaller`.
- Produces: `func newBurstLimiter(perMinute, burst int) *rateLimiter`; `type dayCounter struct{...}` with `func (d *dayCounter) take(key string, limit int) (ok bool, reset time.Duration)`; `func (a *apiAccess) check(c accessCaller, path string) (code string, wait time.Duration)`; `func (a *apiAccess) record(c accessCaller, r *http.Request, bytes int64, code string)`; `func (a *apiAccess) flush() error`.

- [ ] **Step 1: Write the failing tests**
  - `TestVisitorDailyLimit`: 1000 requests spread over the day are served, number 1001 gives 429 `daily_limit` with `Retry-After` equal to the seconds until 00:00 UTC, and the next UTC day it is served.
  - `TestPollingRoutesSkipTheDay`: each request an open tab repeats, with the query the site sends, leaves the day of a visitor and an account at 0, number 241 (301 for an account) at once gives `rate_limit`, and for a key it counts.
  - `TestOtherRequestsUseTheDay`: sub-paths, and the same routes with another, an extra or a repeated parameter (`?mem=1`, `window=720h`, `since=0`), each use up one.
  - `TestVisitorBurst`: 240 at once are served, number 241 gives `rate_limit`. A refused request does not raise the day count.
  - `TestVisitorsBehindTrustedProxy`: a different forged leftmost `X-Forwarded-For` per request still hits one limit. Two addresses in one IPv6 /64 share one.
  - `TestIndistinctVisitorsUnlimited`: from a private peer without `trustedProxies` visitors are never limited and one warning is logged.
  - `TestKeyLimits`: a key with 1/min and burst 10 gets 10 at once and then one after a minute. Two keys of one user have separate limits.
  - `TestKeyDaySurvivesRestart`: usage is flushed and a new service on the same store continues the count.
  - `TestObserveServesEverything`: in `observe` every row of `TestClassify` answers 200. Callers without access get `X-CoreScope-API-Notice` with the date and the docs link, visitors do not. After `flush` the client without access is in `APIUnkeyedSince` and the would-be refusals are in `api_visitor_days`.
  - `TestDayCounterBounded`: at 100,000 keys a new key is served without being counted, with one warning.
  - `BenchmarkAccessGate`: visitor and key with 10,000 known addresses.
- [ ] **Step 2: Run them.** `go test -run 'Visitor|Polling|KeyLimits|KeyDay|Observe|DayCounter|Indistinct' .` Expected: FAIL.
- [ ] **Step 3: Implement.** Check room in the day, then the minute, then count. Count response bytes with a writer that has `Unwrap`, and do not wrap WebSocket upgrades. Flush every 60 seconds and in `closeUserManagement` before the store closes, prune in the janitor. The buffer for clients without access holds at most 5,000 entries; the agent goes through `users.CleanLabel` and is cut at 120 characters.
- [ ] **Step 4: Run tests and benchmark.** `go test .` and `go test -run '^$' -bench AccessGate -benchmem .` Expected: PASS. Put the ns/op in the commit message. More than 20,000 ns/op means a database read or a scan is on the path: find it.
- [ ] **Step 5: Commit** `feat(server): API limits, usage counts and observe mode`

### Task 7: WebSocket

**Files:** Modify `cmd/server/websocket.go`, `cmd/server/api_access.go`. Create `cmd/server/websocket_access_test.go`.

**Interfaces:**
- Consumes: `callerFrom`, `accessCaller`.
- Produces: `func (h *Hub) CloseCallers(match func(accessCaller) bool) int`; `Client.caller accessCaller`.

- [ ] **Step 1: Write the failing tests** with a real `httptest` server:
  - `TestWSRefusedWithoutPass`: 401 before the upgrade on `/ws` and on `/any/other/path`.
  - `TestWSKeyNeedsLiveFeed`: a key without live feed gets 403 `live_feed_not_allowed`. With it, 2 connections open and the third gets 429 `rate_limit`. After closing one, a new one opens.
  - `TestWSClosesOnRevokeAndDisable`: the open socket receives a close frame within 2 seconds.
  - `TestWSClosesAtExpiry`: with a short ping interval, a visitor socket closes after its pass expires.
  - `TestWSObserveAndOff`: served without credentials.
- [ ] **Step 2: Run them.** `go test -run TestWS .` Expected: FAIL.
- [ ] **Step 3: Implement.** Check expiry on the ping tick. Call `CloseCallers` from `reloadKeys` and `dropAccount`, outside the hub lock. Add `live_feed_not_allowed` (403) to the refusal table in the spec.
- [ ] **Step 4: Run with the race detector.** `go test -race -run 'WS|Hub|Access' .` Expected: PASS.
- [ ] **Step 5: Commit** `feat(server): access rules for the live feed`

### Task 8: Key routes, mails and export

**Files:** Create `cmd/server/api_key_handlers.go`, `api_key_mail.go`, `api_key_handlers_test.go`. Modify `auth_routes.go`, `account_export.go`, `openapi.go`, `types.go` (`ClientUserManagement.APIAccess string` with `json:"apiAccess,omitempty"`), `routes.go` (`handleConfigClient`), `location_privacy_leak_test.go`.

**Interfaces:**
- Produces, registered only when the mode is not off:

| Route | Body | Answer |
|---|---|---|
| `GET /api/terms` | | `{text, hash}` |
| `GET /api/account/api-keys` | | `{keys: [...]}` with usage of the last 7 days |
| `POST /api/account/api-keys` | `{name, url, purpose, expectedPerDay, acceptTerms}` | 201, key |
| `POST /api/account/api-keys/{id}/token` | | `{token, key}`, `Cache-Control: no-store` |
| `DELETE /api/account/api-keys/{id}` | | 204 |
| `GET /api/admin/api-access` | | `{mode, keys, usage, visitorDays, unkeyed}`, 30 days |
| `POST /api/admin/api-keys/{id}/approve`, `PUT /api/admin/api-keys/{id}` | `{perDay, perMinute, burst, liveFeed, note}` | key |
| `POST /api/admin/api-keys/{id}/reject`, `.../revoke` | `{note}` | key |

  Key JSON: `id, name, url, purpose, expectedPerDay, status, note, prefix, hasToken, perDay, perMinute, burst, liveFeed, createdAt, decidedAt`, and for admins also `owner` and `reviewer` (`auditUserRef`). The token hash is never returned.

- [ ] **Step 1: Write the failing tests**
  - `TestAPIKeyFlow`: request, approve with 1/min and burst 10, create the token, `GET /api/nodes` with it is served, revoke, 401.
  - `TestAPIKeyRequestRules`: `acceptTerms` false gives 400; the 4th pending gives 409; without CSRF 403; with a device token 403.
  - `TestAPIKeyAdminOnly`: all admin routes give 403 for a normal user.
  - `TestAPIKeyMails`: a request mails each active admin once. A decision mails the owner with the note and the limits. No mail contains `csk_`.
  - `TestAPIKeyAudit`: actions `apikey.request`, `.approve`, `.limits`, `.reject`, `.revoke`, `.token`, `.delete`, with the key id and never the token.
  - `TestExportHasAPIKeys`: name, purpose, status, limits, dates and usage; no hash.
  - Entries for the new GET routes in `leakRouteParams` or `adminOnly`, and all routes in the OpenAPI document.
- [ ] **Step 2: Run them.** `go test -run 'APIKey|ExportHas|LocationLeakRoutes|OpenAPI' .` Expected: FAIL.
- [ ] **Step 3: Implement**, following `proposal_handlers.go` and `claim_request_mail.go`. Call `reloadKeys` after every change, before answering.
- [ ] **Step 4: Run the package, also with `-tags e2etest`.** Expected: PASS.
- [ ] **Step 5: Commit** `feat(server): request, approve and use API keys`

---

## Milestone 3: the site

### Task 9: Renewal, limit state and banner

**Files:** Modify `public/api-base.js`, `public/app.js` (`connectWS`), `public/index.html`, `public/style.css`. Create `public/api-limit.js`, `tests/unit/test-api-access-client.js`. Modify `test-all.sh`.

**Interfaces:**
- Produces: `CSApi.renewPass() -> Promise<boolean>`; `CSApi.limitedUntil() -> number` (ms, 0 when not limited); window events `cs-api-limited` with `detail: { until }` and `cs-api-pass-blocked`.

- [ ] **Step 1: Write the failing tests** with `loadApiBase` and a fake `fetch` and clock:
  - 10 parallel requests that get 401 `visitor_pass_required` cause exactly 1 `POST /api/visitor-pass`, and all 10 are repeated once and succeed.
  - The same with code `api_key_required`.
  - A repeat that gets 401 again returns that response, sends `cs-api-pass-blocked` once and does not loop.
  - A 401 from `/api/auth/me` or with another body renews nothing. The caller can still read the body.
  - A POST is repeated with the same body.
  - 429 `daily_limit` with `Retry-After: 3600` sends `cs-api-limited`. Until then `CSApi.fetch('/api/nodes')` rejects with `code: 'daily_limit'` without a network call, while `/api/auth/`, `/api/account`, `/api/admin/`, `/api/config/client` and `/api/terms` go through. After the hour a request goes out again. `cs-auth-changed` clears the limit at once.
  - 429 `rate_limit` sends no event and sets no limit.
  - Socket: with `apiAccess` on, a failed connect renews before the next one, 20 failures in 60 seconds renew once, and while limited no socket is opened. With `apiAccess` off there is no renewal.
  - Banner texts: visitor "You reached today's limit for visitors. Log in or create a free account to continue." with links to `#/account/login` and `#/account/register`; logged in "You reached today's limit. It resets at HH:MM."; blocked cookies "This site needs cookies to load data. Allow cookies for this site and reload."
- [ ] **Step 2: Run it.** `node tests/unit/test-api-access-client.js` Expected: FAIL.
- [ ] **Step 3: Implement.** Renew at most once per 5 minutes for sockets. Read the code from `res.clone()`. The banner is one element with `role="status"`, and it disappears when the limit ends.
- [ ] **Step 4: Run it with the neighbours.** `node tests/unit/test-api-access-client.js && node tests/unit/test-api-base.js && node tests/unit/test-frontend-helpers.js && npx eslint public/*.js` Expected: PASS.
- [ ] **Step 5: Commit** `feat(ui): renew the visitor pass and show the daily limit`

### Task 10: Terms page and key requests

**Files:** Create `public/api-terms.js`, `public/api-keys.js`, `tests/unit/test-api-keys-ui.js`. Modify `public/account.js` (tab "API keys", `?tab=api`, only when `MC_USER_MGMT.apiAccess`), `public/account.css`, `public/index.html`, `test-all.sh`.

**Interfaces:**
- Produces: `window.CSApiKeys = { mount(el), unmount(), _test }`; page `api-terms` through `registerPage`.

- [ ] **Step 1: Write the failing tests**
  - The terms page shows the text escaped with line breaks kept, and explains in three steps how to get a key, with an example `curl -H "Authorization: Bearer csk_..."`.
  - The form does not send without the terms box ticked. A 409 shows the server's text.
  - The list shows status, note, limits, prefix and usage. "Create key" only for approved keys without a token, "Replace key" with an inline confirm when there is one.
  - The token is shown once with a copy button and "You will not see this key again." It is not in the DOM after `unmount` and never in `localStorage` or the URL.
  - A name such as `<img src=x onerror=1>` renders as text.
- [ ] **Step 2: Run it.** `node tests/unit/test-api-keys-ui.js` Expected: FAIL.
- [ ] **Step 3: Implement.** No browser dialogs. Link the terms page from the account tab, the banner and the site's "More" menu; a new menu entry touches `index.html`, `bottom-nav.js`, `nav-drawer.js` and the nav-priority test.
- [ ] **Step 4: Run it, the account suites and eslint.** Expected: PASS.
- [ ] **Step 5: Commit** `feat(ui): API terms and key requests`

### Task 11: Admin tab

**Files:** Create `public/admin-api.js`, `tests/unit/test-admin-api-ui.js`. Modify `public/admin.js` (`{ id: 'api', label: 'API', mod: 'CSAdminApi', when: apiAccessOn }`), `public/index.html`, `test-all.sh`.

- [ ] **Step 1: Write the failing tests**
  - The header shows the mode. In `observe` it says "Counting only. Nothing is refused."
  - Pending requests come first, with owner, purpose, URL and expected requests. The approval form starts at 5000, 60, 60, live feed off.
  - Approve, reject, edit limits and revoke send the bodies of Task 8, and only the affected row is redrawn.
  - "Clients without access" lists address, agent, requests and MB for 30 days, sorted by requests. "Visitors" lists addresses per day and how many reached the limit.
  - All values are escaped. A `javascript:` URL is shown as text, not as a link.
- [ ] **Step 2: Run it.** `node tests/unit/test-admin-api-ui.js` Expected: FAIL.
- [ ] **Step 3: Implement**, following `admin-observer-logins.js`.
- [ ] **Step 4: Run it, `test-admin-dashboard-ui.js` and eslint.** Expected: PASS.
- [ ] **Step 5: Commit** `feat(ui): API requests and usage for admins`

---

## Milestone 4: proof and docs

### Task 12: Browser test

**Files:** Create `tests/e2e/test-api-access-e2e.js`. Modify `scripts/non-unit-tests.json`, `.github/workflows/deploy.yml` (shard 3, a second `e2etest` server on port 13583 with `apiAccess` in `enforce`, visitor 60/day, a placeholder terms file).

- [ ] **Step 1: Write the test**
  - First visit: home, nodes, packets, map and live load without a console error or a 401.
  - Open tab: replace the pass with an invalid one, navigate, data still loads and the socket reconnects.
  - Limit: after 60 counted requests the banner shows, no further data requests go out for 20 seconds, and after login the page loads again.
  - Key: request, approve as admin, create the key, use it from a cookie-less request context, revoke, 401.
  - A cookie-less request context gets 401 on `/api/packets` and on `/ws`.
  - Terms page, API keys tab and admin tab pass `axeClean`, at desktop width and at 390 px.
- [ ] **Step 2: Run it locally** as described at the top of `test-user-management-e2e.js`. Expected: PASS. Take screenshots of the banner, the request form and the admin tab.
- [ ] **Step 3: Run the existing E2E suites** that CI runs on the server without `apiAccess`. Expected: unchanged.
- [ ] **Step 4: Commit** `test(e2e): API access in the browser`

### Task 13: Docs and full check

**Files:** Create `docs/user-guide/api-access.md`. Modify `docs/user-guide/accounts.md`, `docs/user-guide/configuration.md`, `docs/deployment.md`, `docs/api-spec.md`, `config.example.json` (comment).

- [ ] **Step 1: Write the docs.** For operators: the modes, `trustedProxies`, `openPaths`, the terms file, what `observe` shows, going back. For tool authors: request, header, codes, `Retry-After`, live feed, no keys in web pages or shipped apps. For both: embeds on other sites and the packaged UI on another origin do not work with `enforce`, and a proxy block runs before this check.
- [ ] **Step 2: Run everything**, independent parts at the same time: `make test`, `sh test-all.sh`, `npx eslint public/*.js`. Expected: no failure that `upstream/master` does not have.
- [ ] **Step 3: Commit** `docs: API access for operators and tool authors`

---

## Rollout

These steps are for the operator's servers. Each one needs the operator's OK at that moment.

1. **Integrate on the fork.** Branch from the fork's master and merge `feat/api-access`. `TestAccessRouteWalk` then names the fork-only routes. They stay checked, except the RX path that goes into `openPaths`.
2. **Staging in `enforce`** with a placeholder terms file and `openPaths: ["/api/nodes/declared-regions"]`. Check the site, CoreDrive RX (web and app: login, link, list), MQTT authorization, the mail webhook, and a rollback to `off`.
3. **Before live:** terms text approved by the operator, a backup of `users.db`, and `userManagement.trustedProxies` confirmed to hold the reverse proxy.
4. **Live in `observe`**, with `noticeDate` 30 days ahead and an announcement. The operator's own scripts and agreed partners get keys.
5. **Weekly during those days:** clients without access, and how many visitors would reach the limit.
6. **`enforce`** when the operator says so. Going back is `observe` and a restart.
7. Proxy blocks change only on the operator's word, per client.
