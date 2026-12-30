# API access (optional)

CoreScope's API is open by default: anyone can read it, and so can any other site or tool.
Operators can turn on **API access** to decide who uses the data:

- **Visitors** of the site notice nothing in normal use. Their browser gets a *visitor
  pass* by itself, with a daily limit.
- **Logged-in users** have a higher limit.
- **Tools and other sites** need an API key. A user requests one, an admin approves it.
- Any other request for data is refused.

It is off by default and needs [accounts](accounts.md). Read [For operators](#for-operators)
to turn it on, or [For tool authors](#for-tool-authors) to use a key.

It does not stop someone who deliberately imitates a browser: a script can fetch a visitor
pass too. It then runs into the visitor limit.

## For operators

### Before you start

1. **Turn on accounts** ([setup](accounts.md)). Without `userManagement.enabled` the server
   refuses to start in `observe` and `enforce`.
2. **Back up `users.db`** ([Backups](accounts.md#backups)). Keys, usage and the secret that
   signs the visitor passes are stored in it.
3. **Set `userManagement.trustedProxies`** to the address of your reverse proxy. The proxy
   must append to `X-Forwarded-For`. When the server cannot tell clients apart, visitors have
   no limit at all, and the log says so once (`[users] rate limits by IP are off`).
4. **Set `userManagement.publicBaseUrl`** to the address your visitors use. An open tab renews its
   pass only there: at any other address the renewal gets a 403. With an `https` address the pass
   is a secure cookie, so visitors who use plain `http` get no pass and no data.
5. **Write the terms** in a text file. CoreScope ships no legal text. Points to consider: name
   the source, no republication without permission, no sharing of keys, and access can be
   withdrawn.
6. **Run `observe` first**, and read the [admin tab](#what-the-admin-tab-shows) until you
   know every client in it.
7. **Read [what stops working in `enforce`](#what-stops-working-in-enforce)**.
8. **Warn tool authors**, and give them time to request a key. `noticeDate` tells them the date.

### Configure

```json
"apiAccess": {
  "mode": "observe",
  "noticeDate": "2027-03-01",
  "termsFile": "/app/data/api-terms.txt",
  "openPaths": [],
  "visitor": { "perDay": 1000, "perMinute": 120, "burst": 240 },
  "account": { "perDay": 20000, "perMinute": 300 }
}
```

Restart the server after a change. It refuses to start on an invalid value, and the log says
which one.

| Key | Meaning |
|---|---|
| `mode` | `off` (default), `observe` or `enforce`, see below. |
| `noticeDate` | The date you announced, `YYYY-MM-DD`. Optional. Clients read it in the notice header of `observe`; nothing switches on that date. |
| `termsFile` | Your terms, as plain text. Required in `observe` and `enforce`, and not empty. Read at startup. A relative path is relative to the server's working directory, not to `config.json`, so use an absolute path. |
| `openPaths` | Paths that stay open to everyone, without a key or a limit. Each starts with `/api/` and matches exactly: no wildcards, and nothing below it. |
| `visitor` | Limits per client address (IPv6: per /64). |
| `account` | Limits per account. The burst equals `perMinute`. |

A limit that is 0 or absent gets the default shown above, so 0 does not mean "no limit".

| Mode | What happens |
|---|---|
| `off` | No checks, no visitor pass, no key pages. |
| `observe` | Every request is served. What `enforce` would refuse is counted. Clients without access get the header `X-CoreScope-API-Notice` with the date and a link. Keys can be requested and used. |
| `enforce` | Requests without access or over a limit are refused. |

### What stays open

These work without a pass, login or key, and do not count:

- `/api/healthz`, `/api/health`, `/api/config/client`, `/api/spec`, `/api/docs`, `/api/terms`
  and `/api/visitor-pass`
- `/api/auth/*`, `/api/account*` and `/api/admin/*`, which have their own checks
- the broker hooks (`/api/mqtt-hook/*`), the mail webhooks (`/api/mail/<provider>/webhook`),
  the unsubscribe link and the push relay's enrollment proof
- requests of apps under `/api/repeaters/` with a device token that has a scope for them
- the paths in `openPaths`

Everything else under `/api/` is checked, and so is the live feed (WebSocket).

Requests with the operator key (`apiKey` in the config, at least 16 characters, sent as
`X-API-Key`) have no limit. Use it for your own scripts and
monitoring, and never give it to others: it also opens the operator actions.

**A client app that reads one route without a key** needs that exact route in `openPaths`. A
device token (the login of an app) does not open the data routes, because any user can
create one.

### What counts toward the day

- A day is a UTC day. The counters start again at 00:00 UTC.
- A refused request does not count.
- A live feed connection counts as one request. The messages on it do not count.
- For visitors and accounts, the requests that an open tab of the site repeats by itself do not
  count toward the day, only toward the minute. This holds only for exactly the query the
  site sends:

  | Path | Query |
  |---|---|
  | `/api/stats`, `/api/mqtt/status`, `/api/observers`, `/api/observers/clock-skew`, `/api/analytics/roles`, `/api/ducting`, `/api/perf`, `/api/perf/io`, `/api/perf/sqlite`, `/api/perf/write-sources` | none |
  | `/api/observers/metrics/summary` | `window=1h` |
  | `/api/scope-stats` | `window=1h`, `window=24h` or `window=7d` |
  | `/api/packets/timestamps` | `since=` a UTC time like `2027-01-31T12:00:00.000Z`, at most 24 hours and 5 minutes ago |

- For a key, every request counts, these included.
- A restart sets the counters of visitors and accounts back to zero. Those of keys are kept,
  except for up to a minute when the server is killed.

### Choosing the visitor limit

These figures come from a test, not from a live site.

**One visit** over home, nodes, packets, map and live took 19 requests that count, the live
feed connection included. That was in one tab, by a visitor without saved nodes. The test had
204 nodes. The site reads the node list 500 nodes at
a time, so each load of that list takes one more request per 500 extra nodes.

**An open tab**, measured for 15 minutes and converted to an hour. The test had 2,100 nodes, one
new packet a second and about one new node a minute:

| Page left open | Requests per hour that count |
|---|---|
| Home, channels, observers, performance, *Scopes* and *Roles* in analytics | 0 |
| Packets | 24 |
| Live | 36 |
| Nodes with a region filter | 36 |
| Map | 68 |
| Nodes | 352 |

The nodes page reloads its list for each new node, so its figure follows from the rate of new
nodes in the test. With fewer new nodes it is lower. Packets read the node list once in those 15
minutes. Live reads it again every 10 minutes, so its figure is calculated from that, not measured.

Several people can share one address, for example on a mobile network or in an office, and they
then share one limit. In `observe`, the column *Reached the limit* shows how many addresses
your limit would stop.

### What the admin tab shows

*Admin, API* (`#/admin?tab=api`) has four parts:

- **Requests and keys**: approve or reject a request, change the limits of a key, or revoke
  it. An approval sets the requests per day and per minute, the burst, and whether the key may
  use the live feed. The form starts with 5,000 a day, 60 a minute, a burst of 60 and no live
  feed. The user gets a mail with your note. Each key shows its use over 30 days.
- **Accounts**: the 20 accounts with the most requests over 30 days, with the refused requests, the
  data and the day of the last request. A login that a script uses shows up here. The requests
  that an open tab repeats by itself are not in the number of requests, but their data is.
- **Clients without access**: address, user agent, requests and data over 30 days, for
  requests without a valid pass, login or key. **Look at this list before you switch to
  `enforce`**: these clients stop working. It can hold tools, your own scripts and monitoring,
  pages of other sites, and browsers that block cookies. It lists the 500 clients with the
  most requests, and sums the others. An address gets a row for at most 10 user agents a day, and
  one more row for the rest of them. *Expired visitor pass* sums tabs that were left open;
  those renew their pass in `enforce`.
- **Visitors**: per UTC day the number of addresses, how many reached the limit, and the
  refused requests. In `observe` these are the requests that `enforce` would refuse. They
  include those of clients without access. After a restart the first two start again at zero, so the
  figures of that day are too low.

The figures are at most a minute old, and a normal stop of the server stores the last ones. Decisions about keys take effect on the next request and
are in the audit log (`apikey.*`).

Every active admin gets a mail for each request. A user can have 3 open requests and 5 active
keys. Disabling or deleting an account stops its keys.

**What is stored:** use per key for 400 days, use per account for 30 days, and visitors as daily
numbers without addresses for 30 days. For clients without access the address and user agent are
stored for 30 days. Older rows are also deleted while the mode is `off`, as long as accounts are on. Mention this in your privacy information. The cookie of the visitor pass
(`cs_visitor`) is valid for 24 hours and holds a random id and an expiry, no personal data.

### What stops working in `enforce`

- **Embeds on other sites.** A browser does not send the pass inside a frame on another site.
  `?embed=1` works only on sites under the same registrable domain as the analyzer
  (`www.example.org` can embed `analyzer.example.org`). Elsewhere the frame shows a link to the
  analyzer.
- **Web pages on another origin that read the API**, also those in `corsAllowedOrigins`. A key
  does not help there: the API does not accept one from a page on another origin. Such a site
  uses a key on its own server. One route is an exception for apps: `GET /api/repeaters/info` accepts
  the `Authorization` header from an origin in `corsAllowedOrigins`, for a device token.
- **The packaged UI on a static host or CDN** ([deployment
  modes](../deployment.md#static-host-or-cdn)). It sends no cookies, so it has no pass.
- **Browsers that block cookies.** The page then says that it needs cookies.
- **Many new visitors behind one address.** An address gets at most 30 new passes an hour from
  `POST /api/visitor-pass`. The page then says from what time it loads data again.
- **The packet and node line of `./manage.sh status`.** The script reads `/api/stats` without a
  key and leaves the line out when that fails. The container status and health stay. With
  `/api/stats` in `openPaths` the line returns, but then everyone can read that path.
- **Monitoring that reads a data route**, such as `/api/stats`. Use `/api/healthz`, or send the
  operator key.

A block in your reverse proxy or firewall runs before this check. A client you blocked there
stays blocked, also with a valid key, until you lift the block.

### Going back

Set `mode` to `observe` or `off` and restart. Keys and usage stay in `users.db` and work again
when you turn it back on. A client that sends its key while the mode is `off` is served like any
other.

## For tool authors

### Get a key

1. Create an account on the site and log in.
2. Open *My account, API keys* (`#/account?tab=api`) and fill in the request: a name, the URL of
   your site or app (optional), what you need the data for, and how many requests per day you
   expect. Accept the terms.
3. You get a mail when an admin has decided. After an approval, choose *Create key* on the
   same page.

The key starts with `csk_` and is shown once. Copy it then. *Replace key* makes a new one, and
the old one stops working at once. The page also shows your limits and your use of the last 7
days.

You can have 3 open requests and 5 active keys. You can send 5 requests at once, and one more
every 4.8 hours.

### Use it

Send the key in the `Authorization` header of every request:

```bash
curl -H "Authorization: Bearer csk_..." "https://analyzer.example.org/api/nodes?limit=50"
```

- **Only in this header.** A key in the URL is ignored, and URLs end up in logs.
- **Never in a web page.** Everyone can read it there, and the API does not accept a key from a
  page on another origin. Let your server fetch the data and serve it to your pages.
- **Embeds and copies of the site do not take a key.** A frame with `?embed=1` on another domain, and
  the packaged UI on a host of your own, get no data while the operator refuses requests without
  access. Link to the analyzer, or show the data from your own server.
- **Not in an app you ship.** All its users would share one limit, and the key can be read from
  the app. Let the app ask your own server.
- **One key for each tool.** You can then replace or delete one without stopping the others.

The routes are described at `/api/docs`, which needs no key. A key opens the data routes, not the
account and admin routes.

### Limits

A key has a limit per UTC day, a limit per minute and a burst. The burst is how many requests you
can send at once. It fills up again at the rate per minute. Every request counts, except one that
is refused.

### When a request is refused

The answer is JSON. Decide on `code`, not on the text in `error`. An answer without a `code`, such as
a 403 page or a closed connection, can come from a block in the operator's proxy or firewall. A key
does not lift it: ask the operator.

```json
{"error": "this data needs an API key", "code": "api_key_required", "docs": "https://analyzer.example.org/#/api-terms"}
```

| Status | `code` | What to do |
|---|---|---|
| 401 | `api_key_required` | Send a key. |
| 401 | `api_key_invalid` | The key is wrong, replaced, deleted or revoked. Stop, and look at your account page. A login cookie does not help while you send this key. |
| 401 | `visitor_pass_required` | For pages of the site itself. They renew their pass on their own. |
| 403 | `live_feed_not_allowed` | Your key has no live feed. Ask the admin. |
| 429 | `rate_limit` | Too many requests at once or in a minute, or a third live feed connection. Wait. |
| 429 | `daily_limit` | The day is used up. It starts again at 00:00 UTC. |

Every 429 has a `Retry-After` header with the seconds to wait. Wait that long before the next
request.

While the site only observes, nothing is refused. A response to a request without a valid key
then has the header `X-CoreScope-API-Notice`, with the date from which a key is needed if the
operator set one.

### Live feed

New packets arrive over a WebSocket at `/ws`. Your key needs the live feed for it, which the
admin sets at the approval, so say in your request that you want it. Send the same header. An
example with the Node.js package `ws`:

```js
const WebSocket = require('ws');
const ws = new WebSocket('wss://analyzer.example.org/ws', {
  headers: { Authorization: 'Bearer ' + process.env.CORESCOPE_KEY }
});
ws.on('message', (data) => console.log(JSON.parse(data)));
ws.on('unexpected-response', (req, res) => console.log('refused:', res.statusCode, res.headers['retry-after']));
```

A key can hold 2 connections at a time. Each new connection counts as one request, so wait
between attempts to reconnect. The server refuses before the upgrade, with the statuses above.
While the site refuses requests without access, it closes the connection when the key is revoked,
replaced or deleted, when it loses the live feed, and when your account is disabled. While the site
only observes, an open connection stays.
