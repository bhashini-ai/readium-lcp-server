# PostgreSQL for LCP and LSD

A reader can acquire a book on ai-1 and register a device on ai-2. Both LCP
instances see the same issued license. Both LSD instances see the same device
history. Neither host copies a live database file to the other.

Use **two empty databases on one HA PostgreSQL cluster**, through its writable
endpoint. LCP owns content keys and licenses; LSD owns status and device events.
The Books application's own database and the encrypted publications on disk
are separate. This is a fresh installation, not a SQLite migration.

## 1. Prepare the databases once

Have the administrator create `readium_lcp` and `readium_lsd` with separate
non-login owners and application logins `lcp_app` and `lsd_app`. Do not use
application logins for DDL. From the repository root, with the intended
database owner and verified connection already selected, run each script
**once per database**, not once per host:

```sh
psql -X -w -1 -v ON_ERROR_STOP=1 -d readium_lcp -f dbmodel/postgres/lcp/V1__license_server.sql
psql -X -w -1 -v ON_ERROR_STOP=1 -d readium_lsd -f dbmodel/postgres/lsd/V1__status_server.sql
```

Restrict CONNECT and schema USAGE to the appropriate roles and remove public
schema CREATE privileges. Each application needs SELECT on its own
`readium_schema` marker. Grant the following in its database only:

| Login | Additional privileges |
|---|---|
| `lcp_app` | SELECT and INSERT on content and applied_patch; SELECT, INSERT and UPDATE on license and status_notification; DELETE only on status_notification |
| `lsd_app` | SELECT and INSERT on event; SELECT, INSERT and UPDATE on license_status and rights_change; USAGE on the identity sequences |

See [the isolated test setup](../../scripts/test-postgres.sh) for example grants.
Its socket-only trust authentication is **not** a production configuration.

## 2. Connect both hosts to the writer

Mount each service's own private file read-only. Set the environment variable
to the **path**, not the URL. Each file contains one PostgreSQL URL, for example:

| Variable | Example file contents (credentials omitted) |
|---|---|
| `READIUM_LCP_DATABASE_FILE` | `postgresql://lcp_app@db.example.org:5433/readium_lcp?sslrootcert=/run/secrets/db-ca.pem` |
| `READIUM_LSD_DATABASE_FILE` | `postgresql://lsd_app@db.example.org:5433/readium_lsd?sslrootcert=/run/secrets/db-ca.pem` |

Use the real writer name covered by the server certificate. Supply credentials
privately, URL-encoding any password in the file. Mount the trusted CA. Do not
put secrets in images, Git, command lines or logs. Provision the same new LCP
signing identity securely on both hosts and configure authenticated LCP/LSD
callbacks. For the [two-host Docker deployment](../../docker/readme.md), the launcher
sets the database file path for each service and expects the exact URL shape documented
there, including `sslrootcert=/run/readium/db-ca.pem`.

TCP connections require `verify-full`. The file overrides the YAML database URL.
A bad file, missing schema, wrong service or standby prevents startup. There
is no SQLite fallback. Only for local development without a file override,
set `READIUM_DEVELOPMENT=true` and specify an explicit SQLite URL.

Each process permits 12 open and 4 idle connections (48 maximum across four
processes). Idle connections expire after 2 minutes; the maximum connection
lifetime is 5 minutes. These pool limits are separate from PostgreSQL's
idle transaction timeout. Timeouts: connect 5 s, startup probe 8 s,
lock 3 s, statement and idle transaction 15 s, socket read/write 20/10 s.
New connections use the configured writer endpoint. The pool does not elect
a primary or guarantee that an interrupted transaction committed.

## 3. Retry the same operation safely

- Encrypt outside the server and register the already stored publication.
  An exact retry is safe; a changed publication needs a new content ID.
- Repeating issuance for the same provider, reader and content returns the
  original license ID with current rights. For distinct acquisitions, supply
  a stable `Idempotency-Key` per acquisition. Reuse it with the same payload.
- LCP commits the license and a notification together, then wakes its local
  dispatcher. The wakeup is only a hint: both hosts still poll every second
  when idle. If one stops, the other can deliver the saved notification.
  Re-delivery never resets the license status. A brief 404 on a new status
  calls for another status GET, not a second license request.
- Keep the same lending policy on both hosts. The managed configuration
  disables renewal and return. Direct requests for disabled actions get 403,
  even if a reader cached an old link. Purchases have no loan end. A loan
  gets a renewal limit only when issued with `renew: true` and positive
  `renting_days`. Turning renewal on later does not grant a missing limit.
  Returns require `return: true` and an unexpired loan.
- Device registration counts each device once. For renewals supply an absolute
  end time or, for a relative extension, an `Idempotency-Key` stable across
  retries. A new relative extension requires a new key.
- LSD persists a pending change before calling LCP. The internal PostgreSQL
  PATCH endpoint requires an `Idempotency-Key` and an absolute rights end;
  LSD supplies both automatically. LCP records the operation
  with the absolute rights end. After a lost reply, either LSD worker can
  finish the pending change without applying it twice. Claims expire after
  30 seconds. Conflicting changes must wait for reconciliation. Do not delete
  pending rows or issue a new key to get around a conflict.
- While a change is unresolved, LSD returns 503 instead of serving the old
  status, a fresh license or a list containing that status. Retry the same
  operation or let the recovery worker finish it. A missing status is 404;
  a database outage is not evidence of a missing license.
- Events are ordered by timestamp, then event ID. The higher ID wins when
  two device events share a timestamp.

## 4. Verify before routing readers

With Go 1.21+ and native PostgreSQL tools on PATH, as a non-root user, run:

```sh
bash scripts/test-postgres.sh -race -v
```

This starts a disposable Unix-socket-only cluster, applies both schemas, tests
two independent pools per service and removes the cluster on exit. It checks
connection limits, concurrent registration, notification recovery, a lost
PATCH response, replay, event ordering and closed database responses. Normal Go
tests skip these integration cases without the test socket.

Before deployment, test the actual HA endpoint in staging: promote the standby
during issuance and during a rights change, repeat the same requests on the
peer, and verify one license, one event and correct current rights. Confirm
that a standby or unavailable writer fails readiness. Verify backup and restore
of both databases, signing material and matching publication files together.
Stop traffic if verification fails. Rolling an image back does not undo writes.
