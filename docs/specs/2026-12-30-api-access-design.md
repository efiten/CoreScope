# API access: visitor pass, accounts and API keys

Status: approved 2026-12-30, built. For operators and tool authors: `docs/user-guide/api-access.md`.

## Intent

An operator can decide who uses the data of their analyzer. Other sites and tools need
an API key that a registered user requested and the operator approved. People who use the
site itself notice nothing in normal use.

A rate limit alone does not reach that goal. With 1,000 requests a day a client can fetch
200 packets every 86 seconds, store them and publish them on its own site.

## Goals

- A client without a visitor pass, a login or an API key gets no data, over HTTP or `/ws`.
- The operator sees who uses the API and what for, and can stop one user without touching others.
- Registered users have room to spare on the site.
- The change can run in a count-only mode first, so tool authors get time to request a key.

## Non-goals

- Stopping someone who deliberately imitates a browser. They can fetch a visitor pass too.
  Over HTTP they then run into the visitor limit. A socket opened with a pass still delivers the
  live packets. Both break the terms, and the address can be blocked.
- A login for every visitor.
- Paid plans, self-service quota changes, or per-dataset permissions on a key.
- Access to the MQTT broker, which is a separate way to get mesh data.

## What would make this a failure

- A visitor sees an error on a normal visit. The banner at the daily limit is intended.
- MQTT authorization, mail webhooks, logins or an app that uses a device token stop working.
- A tool can skip the approval by using a login or a device token.

## Measurements

Access logs of one public instance, 2026-12-23 to 2026-12-29, `/api/` only, without the
MQTT and mail hooks. Logins are not visible in these logs.

| | Browser on the site | Everything else |
|---|---|---|
| Client addresses | 649 | 501 |
| Requests per address per day, p50 / p95 / p99 / max | 76 / 1,817 / 3,820 / 15,634 | 4 / 3,251 / 4,434 / 8,351 |
| Addresses over 1,000 on at least one day | 48 | 14 |
| Addresses a 120/min limit with burst 240 would refuse | 0 of 649 | 0 of 508 |

`/api/stats` and `/api/packets/timestamps` were 50% of the browser requests: open tabs poll them.
Without those two and the always-open routes below, 18 of the 649 browser addresses went over
1,000 on at least one day, and 4 over 2,000.

## Approaches

1. **In the Go server (chosen).** It knows sessions, and already has
   hashed tokens, token buckets (`cmd/server/auth_ratelimit.go`) and a request-and-approve
   flow (`cmd/server/proposal_handlers.go`). Most work of the three.
2. **In the reverse proxy.** Quick, but it cannot check whether a session cookie is real and
   has no request flow. Refusals in the proxy's log can also lead to a block of the address for
   other sites on the same host, where a tool bans on that log.
3. **Proxy first, server later.** Slows clients down sooner, is built twice, and has the
   drawbacks of 2 in the meantime.

Tools without a key are refused completely, with no free allowance.

## Who gets what

The first matching row decides.

| Caller | Recognised by | Limit (default) |
|---|---|---|
| Operator | valid `X-API-Key` (existing rules) | none |
| Tool or other site | `Authorization: Bearer csk_...`, approved and active | set per key at approval; form default 5,000/day and 60/min with burst 60 |
| Registered user on the site | valid `cs_session` cookie of an active account | 20,000/day per account, 300/min |
| Visitor on the site | valid `cs_visitor` cookie | 1,000/day per address, 120/min with burst 240 |
| Anyone else | | refused |

- An invalid, revoked or expired key is refused. It never falls back to a cookie.
- **A device token does not open the data routes.** Any registered user can create one, so it
  would be a way around the approval. It keeps working on the routes in `bearerScopesFor`.
- A session cookie copied into a script does work, up to the account's limit. The terms forbid
  it, and usage is visible per account.
- The address is the rightmost untrusted one (`clientIPRightmost`), IPv6 per /64. It uses
  `userManagement.trustedProxies`. When addresses cannot be told apart, visitors get no limit
  and one warning is logged, like the existing limiters.
- The counters hold 100,000 addresses a day. An address after those gets no daily limit that day,
  only the one per minute, and one warning is logged.
- A limit of 0 or an absent one means the default. The burst of an account equals its limit per minute.
- A day is a UTC day. Refused requests do not count.
- For visitors and accounts, the requests an open tab repeats by itself count toward the per-minute
  limit only, and only with the query the site sends then:
  - without a query: `/api/stats`, `/api/mqtt/status`, `/api/observers`, `/api/observers/clock-skew`,
    `/api/analytics/roles`, `/api/ducting`, `/api/perf`, `/api/perf/io`, `/api/perf/sqlite` and
    `/api/perf/write-sources`
  - `/api/observers/metrics/summary?window=1h`
  - `/api/scope-stats` with `window=1h`, `24h` or `7d`
  - `/api/packets/timestamps` with a `since` in the format of `toISOString`, at most 24 hours old (the
    longest timeline of the live page) plus 5 minutes for a browser clock that is behind

  Any other path or query, also an extra or repeated parameter, counts toward the day as usual. For a
  key everything counts. Packets, nodes and messages always count.

### WebSocket

- Visitors and accounts may connect. A connection counts as one request, and the existing
  `webSocket` limits per address stay in force.
- A key gets `/ws` only when the admin ticks "live feed" at approval. The default is no, and one
  key may hold 2 connections.
- The hub knows who owns a socket. In `enforce` it closes the socket when the pass or session expires, when the
  key is revoked, or when the account is disabled or deleted. The site then reconnects with a new pass.
  In `observe` it closes none.

### Always open

These are not checked and not counted:

- `/api/healthz`, `/api/health`, `/api/config/client`, `/api/spec`, `/api/docs`, `/api/terms`
- `/api/auth/*`, `/api/account*`, `/api/admin/*`: they have their own checks
- `/api/repeaters/*` requests that carry a valid device token with a matching scope. This adds
  `GET /api/repeaters/info`, the catalog, to `bearerScopesFor` for the repeater scopes, so apps
  that claim repeaters can still list them. Node and packet data needs a key.
- `/api/mqtt-hook/*`, `/api/mail/*/webhook`, `/api/notifications/unsubscribe`,
  `/api/push-relay/enrollment-proof`
- `/api/visitor-pass`
- CORS preflights
- exact paths in `apiAccess.openPaths`. A client app that reads one data route without a key gets
  that route there.

Everything else under `/api/` is checked, unknown paths included, and so is every request with
`Upgrade: websocket`: `wsOrStatic` upgrades at any path. A test walks all registered routes and
fails when a route is neither checked nor on this list.

## Visitor pass

- A random id and an expiry, signed with HMAC-SHA256. Cookie `cs_visitor`: HttpOnly, Secure
  under the same rule as `cs_session`, SameSite=Lax, valid 24 hours. It holds no personal data.
- The server sets it with an HTML page, when the request accepts `text/html` and its pass is absent,
  invalid or has 12 hours or less left. That page must then not be stored by a shared cache.
- `POST /api/visitor-pass` issues a new one. It requires the site's own Origin
  (`requireOrigin`) and is limited to 30 per hour per address.
- `CSApi.fetch` handles a 401 with code `visitor_pass_required` or `api_key_required` (a browser
  over plain HTTP does not say that it is on the same origin): it requests a pass once,
  shared by all waiting requests, and repeats the request once. The WebSocket reconnect asks for
  a pass before it connects when the previous attempt failed. A renewal that does not answer in 15
  seconds is given up. After a 429 the page asks no pass before the time in `Retry-After`, and says so.
- The signing secret is stored in `users.db`, so a restart does not invalidate open tabs.
- Browsers with cookies blocked cannot use the site without this pass. They see a message that
  says so.

### Other origins

A `SameSite=Lax` cookie is not sent inside an iframe on another site. Under `enforce`, `?embed=1`
therefore works only on sites under the same registrable domain as the analyzer. Embeds elsewhere,
and origins in `corsAllowedOrigins` that read data routes from the browser, stop working. That
follows from the intent: such a site uses a key on its own server. An embed without a pass shows a
link to the analyzer. The access logs cannot show who embeds today, because `embed=1` sits in the
URL hash.

## API keys

**Request.** On the account page, a user fills in: name, site or app URL (optional), what it is
for, expected requests per day, and acceptance of the terms. At most 3 open requests and 5
active keys per user, and 5 requests at once with one more every 4.8 hours. Admins get a mail.
Text a user wrote is quoted line by line in it, so it cannot pass for the mail's own text.

**Decision.** Admin gets a tab "API". It lists requests, keys and usage. An admin approves with a
daily limit, a per-minute limit and a burst, or rejects with a note. The burst lets a client with a low
rate, such as 1 request a minute, fetch a few pages or endpoints in a row. An approval can carry a
note too, for agreed conditions such as a source credit. The user gets a mail.

**Key.** After approval the user creates the key on the account page. It is shown once and stored
as a hash, with a short prefix to recognise it. Creating it again replaces the old one at once.

**Stopping.** An admin can revoke a key or change its limits, a user can delete it. A disabled or
deleted account stops its keys. All of this takes effect on the next request and goes to the
audit log.

**Use.** Only in the `Authorization` header, never in the URL, because URLs end up in logs. Keys
are for servers and apps. They get no CORS support: a key in a web page is public.

An app that ships one key to all its users shares one limit, and the key can be read from the
app. The user guide says this.

## Answers to a refused client

| Case | Status | `code` |
|---|---|---|
| No pass, login or key | 401 | `visitor_pass_required` for a same-origin browser request (`Sec-Fetch-Site: same-origin`), otherwise `api_key_required` |
| Bad or revoked key | 401 | `api_key_invalid` |
| Daily limit | 429 with `Retry-After` | `daily_limit` |
| Per-minute limit, or a third live feed connection of a key | 429 with `Retry-After` | `rate_limit` |
| Live feed with a key that has no live feed | 403 | `live_feed_not_allowed` |

The body is JSON with `error`, `code` and a `docs` link to the page about keys. `/ws` refuses
before the upgrade with the same statuses.

On `daily_limit` the site stops polling and shows one banner. Visitors read: "You reached today's
limit for visitors. Log in or create a free account to continue." Logged-in users read when the
limit resets. UI text is English only.

## Terms

A page at `#/api-terms`, linked from the site and from the key request. The operator supplies the
text through `apiAccess.termsFile`, which must exist when `mode` is not `off`. Staging may use a
placeholder. The key stores when the terms were accepted and a hash of the text. The request names the
hash of the text the user saw. When the text has changed since, the request is refused and the user
reads it again. A later change
of the text does not ask existing key holders again. Starting points for the text: name the source, no copy or republication
without permission, no sharing of keys, and access can be withdrawn. CoreScope ships no legal
text. The operator writes and checks it.

## Configuration

```json
"apiAccess": {
  "mode": "off",
  "noticeDate": "",
  "termsFile": "",
  "openPaths": [],
  "visitor": { "perDay": 1000, "perMinute": 120, "burst": 240 },
  "account": { "perDay": 20000, "perMinute": 300 }
}
```

- `off` (default): no checks, no cookie, no key UI. Existing installs do not change.
- `observe`: everything is served. Requests that would be refused are counted. Clients without
  a pass, login or key get the header `X-CoreScope-API-Notice` with `noticeDate` and the docs link.
  Keys can be requested and used. A same-origin browser request without a valid pass gets a new
  pass on its response, because no 401 makes the page ask for one. When its pass had expired, it
  gets no notice.
- `enforce`: refusals are real. The switch is made by a person, never by a date.

`observe` and `enforce` need `userManagement.enabled`, or the server stops at startup. The packaged
UI on another origin sends no cookies, so it does not work with `enforce`. The deployment docs
say so.

## Data and performance

New tables in `users.db`, written only through `internal/users`:

- `api_keys`: owner, request fields, status, note, token hash and prefix, limits, timestamps, reviewer
- `api_usage`: requests, bytes and refusals per key and per account per day, kept 400 days for keys
  and 30 days for accounts
- `api_visitor_days`: per day the number of visitor addresses, how many reached the limit, and how
  many requests were or would be refused. It holds no addresses.
- `api_unkeyed_usage`: day, address, user agent, requests and bytes of clients without access,
  at most 500 clients a day, kept 30 days, visible to admins only. An address gets at most 10 user
  agents a day and one row for the rest of them. Two more rows a day hold sums
  without an address: further clients, and requests with an expired pass (tabs left open). Admins see
  the 500 clients with the most requests over 30 days and one sum of the rest, with their number.
- `server_secrets`: the signing secret

These tables get their own migration list and version table (`api_access_schema`), separate from the
numbered list in `internal/users/schema.go`. That list runs by position: two builds that add
different entries at the same number skip each other's migration on a shared database. The separate
list avoids that, and an older build still starts on the database.

A response behind the gate never enters a shared cache: with a cookie on it, it is sent as
`no-store`, otherwise `public` in its `Cache-Control` becomes `private`.

The check runs on every API request. It must not read the database per request for visitors and
keys: keys are cached in memory and updated on every change, usage is written once a minute. A
restart can lose up to a minute of key usage, and resets visitor and account counters. Every map
has a size limit. A benchmark covers the check with 10,000 known addresses.

## Tests

- Go: every row of the caller table, every refusal, revocation on the next request, a device token
  refused on data routes, `/ws` at `/ws` and at another path, a forged `X-Forwarded-For`, day
  change, restart, `observe` serving everything, and the route walk.
- Frontend unit: one renewal for many simultaneous 401s, no retry loop, the banner.
- Playwright: first visit, expired pass in an open tab, limit reached, key request to approval to
  first use, revocation.

## Rollout

For an operator who turns it on:

1. A test server in `enforce`, with the site, the apps that use it, MQTT authorization, the mail
   webhook and the operator's own scripts checked. Routes that a build adds itself are covered by the
   same check.
2. Live in `observe`, with an announcement and a `noticeDate` 30 days ahead.
3. During those days: read the list of clients without access, give the operator's own tools a key,
   and check the visitor limit against real numbers. Mobile networks can share one address.
4. `enforce` after the operator says so. Going back is `mode: observe` and a restart.

Existing blocks in the reverse proxy stay as they are. Such a block runs before this check, so a
blocked client that gets a key still needs the block lifted, which is a separate decision of the
operator.

## Left to the builder

File layout, cache structure, exact table columns, mail wording, and the layout of the account and
admin sections, following the existing pages.
