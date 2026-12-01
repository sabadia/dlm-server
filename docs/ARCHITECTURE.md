# Architecture

dlm is one Go binary. `dlm serve` runs the daemon; every other command is a client
of a running daemon. The code follows a hexagonal layout: the domain at the core,
use-cases around it, and adapters (HTTP API, MCP, SQLite, download engines) at the
edge. [CONVENTIONS.md](CONVENTIONS.md) has the rules; [PLAN.md](PLAN.md) the plan.

## Layers

```
            REST API (api)     MCP (mcp)     CLI (cli → client)
                   \              |              /
                    +-------- service ----------+        use-cases
                     |   |    |     |     |   |
        scheduler  runner refresh postproc  plugin webhook    run the work
                     |        |
              engine/* (httpx ftp hls dash bt ed2k ytdlp browserx)
                     |
        netclient  ratelimit  cookies  browser  ffmpeg  ytdlp     tools
                     |
                  storage (SQLite)                                persistence
                     |
              domain, settings                                    pure, no I/O
```

- **`domain`, `settings`** hold the entities (task, queue, source, category, ...), the
  task status machine and the layered settings model (`Optional[T]`, resolved as
  Defaults ⊕ Global ⊕ Queue ⊕ Task with the source level of each value). No I/O.
- **`service`** holds the use-cases (`TaskService`, `QueueService`, `SettingsService`,
  `CaptureService`, `RefreshService`, ...) and the `Runner` that executes one task.
  The REST API and the MCP server both call it, which is why they cannot drift apart.
  `service` talks to storage and engines through interfaces.
- **Adapters** never import each other. `api` (huma on `net/http`) and `mcp` expose the
  services; `cli` is a typed REST client (`client`) so it works against any daemon;
  `storage/sqlite` implements the repositories; each `engine/*` is a download protocol.
- **`daemon`** is the composition root: the only package that wires everything,
  starts the long-running components in an `errgroup`, and shuts them down in order.
- **`platform`** is the only place with OS-specific code (build tags). All builds are
  `CGO_ENABLED=0`.
- **`webui`** serves the browser UI (a Flutter web build) from the binary or from
  `server.web_dir`; **`webauth`** hashes and checks the web password (argon2id). `auth`
  holds the tokens and the browser sessions. The web UI is a client of the same `/v1`
  API as the desktop app: it has no routes of its own.

## Life of a download

1. **Resolve** (`POST /v1/resolve`, optional). The engine registry picks the first
   engine whose `Match` accepts the source (browser, hls, dash, ftp, bt, ed2k, ytdlp,
   then http as the catch-all). The engine probes the link and returns a resource
   (files, size, range support, name). For HTTP the probe response is kept open, so a
   one-time URL still works when the download starts. Plugins may rewrite the link
   first (`resolve` hook).
2. **Create.** The task is stored in a queue (default `main`) with its `Source`: the
   link plus everything needed to get it again (original URL, page URL, referrer,
   headers, mirrors, fingerprint). Duplicates are refused. The scheduler is woken.
3. **Schedule.** Each queue has its own slot count; a global cap spans queues. Order
   is priority, then position. Queue time windows, quotas and speed profiles gate it.
4. **Run.** The `Runner` computes the effective settings, asks the engine for a
   `Download`, and runs it with a rate limiter chained task → queue → global.
   Progress goes to the event bus, coalesced; resume state is checkpointed every
   couple of seconds and on exit, so a crash or restart continues where it stopped.
5. **Errors.** Engines classify failures as transient, fatal or link-expired. Transient
   ones are retried with backoff (bounded, `Retry-After` honoured). A link-expired
   failure starts **link refresh**: strategies run in the configured order
   (origin-redirect, page-reload in the headless browser, plugin, then waiting for the
   extension or a manual new URL); a candidate link is probed and its fingerprint is
   compared before the existing segments are resumed.
6. **Post-process.** The task enters `postprocessing`: checksum verification (a
   mismatch deletes the file and downloads again), then the configured actions
   (extract, add-torrent, command, av-scan). Actions fail soft, except an infected
   file. Then the file is sorted into its category folder and the task is `completed`.
7. **Notify.** Every transition is an event on the bus. Webhooks, plugin hooks, SSE
   clients and MCP waiters are subscribers.

All status changes go through one guarded method of the task, and a per-task lock
serialises read-modify-write cycles, which removes the races of a free-for-all
status field.

## The HTTP engine

`engine/httpx` downloads with several connections: it starts one, then adds
connections gradually (slow start), and a connection that finishes steals half of
the largest remaining segment. Responses are validated strictly: a `206` must carry
the `Content-Range` that was asked for, `If-Range` guards against the file changing,
and a server that ignores ranges makes the download fall back to one sequential
stream. The file is written as `name.part` and renamed on completion. Mirrors share
the same segment table: each is probed first and kept only if it serves the same
size with ranges, and a failing mirror is dropped without failing the task.
`engine/segmented` is the shared machinery of the HLS and DASH engines.

Some sites refuse Go's TLS fingerprint (a handshake failure, or a Cloudflare
challenge page). With `http.tls_impersonation: true` (boot config, off by default)
`netclient` retries such a request, if it is idempotent and replayable, through a
transport whose ClientHello copies Chrome's (uTLS), over HTTP/2 or HTTP/1.1 as the
server picks, through the same proxy and with the same TLS verification. Hosts that
needed it are remembered for `http.impersonation_ttl` (default 1h) so their later
requests skip the failing attempt. Challenges that need JavaScript are not solved
here: that is what the internal browser is for.

## Settings

One `Settings` struct is used at every layer, with `Optional[T]` fields. Resolution
picks the nearest layer that sets a value and records which one did, so
`dlm task settings ID` can explain itself. Some fields only make sense at
some levels (concurrency on a queue, a checksum on a task); validation rejects the
rest. Rate limits nest instead of override.

## Storage

SQLite (pure Go driver, WAL) with versioned goose migrations embedded in the binary
and sqlc-generated queries. Tasks, queues, segments, engine state, cookies, refresh
history, categories, webhooks, credentials and plugins are tables; `source`,
`resource` and settings are JSON columns. Timestamps are UTC milliseconds. Writes of
progress are throttled. Secrets (cookie values, webhook secrets, passwords) are
sealed with AES-GCM; the key lives in the OS keyring, or in a 0600 file in portable
mode (`--home`).

## Security model

- The daemon binds to loopback by default; a non-loopback bind needs TLS.
- Every `/v1` and `/mcp` request needs the bearer token (constant-time compare) **or a
  browser session cookie**; `GET /v1/health` and the sign-in operations are public.
  Cross-origin browser calls only work for configured origins, and the server refuses
  cross-site form posts.
- There is no endpoint that fetches arbitrary URLs for the caller, and no secret is
  returned by any response.
- Plugins run in a goja sandbox with no file system, process or network access except
  the hosts their manifest lists, under a time limit per call. Post-action commands
  are executed directly (never through a shell). MCP clients cannot change settings
  that run programs or redirect traffic.

### The web UI

The UI is static code with no data in it; all data comes from `/v1`, which has its own
authentication. What is protected, and how:

- **Two ways in, kept apart.** A bearer token (CLI, desktop app, extension, scripts)
  works on a remote daemon with or without a web password: the password never gates the
  API. A browser signs in with a username and password and gets a session cookie.
- **Who sees the UI.** On the machine the daemon runs on, while no password is set, a
  browser opens straight in (an empty `POST /v1/auth/login` makes a session). From any
  other machine the UI is withheld, and the sign-in refused, until a password is set.
  "This machine" is decided strictly (`TrulyLocal`): a loopback connection, a loopback
  `Host` header (so a DNS-rebinding page cannot pass) and no `Forwarded`,
  `X-Forwarded-*` or `X-Real-IP` header (so a reverse proxy that sends them cannot make a
  remote visitor look local; `Via`, `X-Forwarded-Port`, `CF-Connecting-IP` and `True-Client-IP` count too). A
  proxy on this machine that adds none of them, or a tunnel that rewrites `Host` to `localhost`, still
  looks local to the daemon and would let its visitors in with no password: set a password before putting
  one in front, and do not expose a daemon with no password through one.
- **Password.** Stored as an argon2id hash in `config.yaml` (mode 0600) under
  `server.web_auth`; never returned (`***`) and never written through `PATCH /v1/config`.
  A new password takes effect at once and ends the other sessions. Removing it needs an
  API token, not a browser session.
- **Sessions.** The cookie `dlm_session` is `HttpOnly` and `SameSite=Strict` (`Secure`
  when the daemon serves TLS). Only the SHA-256 of its secret is stored. A session ends
  after 7 days without use, and at the latest 30 days after sign-in; at most 50 exist.
  Cookie requests from another site are refused by the cross-origin check.
- **Guessing.** After five wrong sign-ins from one address (an IPv6 address stands for its /64), each
  further wrong attempt doubles the wait (up to 15 minutes; `429` with `Retry-After`). The table of
  addresses is bounded and drops the quietest when full, never switching the throttle off. At most four
  password checks run at once (each takes 64 MiB), the rest queue, and a request that was let through
  together with others is checked again once it holds a slot. A wrong username costs as much time as a wrong
  password.
- **A browser session is not a token.** It may use the API as an admin does, except to create, rotate or
  revoke tokens, to remove the password, or to change it without the current one (which is itself throttled):
  a session that could mint a token could use it to undo the password that guards it. A read-only token may
  not download file contents (`/content`) any more than it may export cookies.
- **Downloaded files.** `GET /v1/tasks/{id}/content` always answers an attachment of type
  `application/octet-stream` with `nosniff` and `Content-Security-Policy: sandbox`:
  the UI and the API share one origin, so a downloaded page must never be shown. The path
  is resolved through symlinks and must stay inside the task's own location.
- **Headers on the UI.** A strict `Content-Security-Policy` (own origin only, WebAssembly
  allowed), `X-Frame-Options: DENY`, `Referrer-Policy: same-origin`.

## Extension points

| To add | Implement | Register in |
|---|---|---|
| A protocol | `engine.Engine` (`Match`, `Resolve`, `NewDownload`) | `daemon.Run`, in front of `httpx` |
| A link-refresh strategy | `refresh.Strategy` | `daemon.NewServices` |
| A post action | `postproc.Action` | `postproc.Default` and `settings.postActionParams` |
| A site (without Go) | a JavaScript plugin, see [PLUGINS.md](PLUGINS.md) | `dlm plugin install` |
| An API operation | a huma operation plus a CLI command annotated with its operation id | `api`, `cli` |

The last row is enforced: a test fails when an OpenAPI operation has no CLI command.
`docs/CLI.md` and `docs/openapi.json` are generated (`make docs`) and tested to be
current.

### Accepted, on review

An independent review of the web sign-in found these, which were weighed and left as they are:

- **An admin can point a completed task at any file** (`PATCH /v1/tasks/{id}` may change `dir` and `name` of a
  completed task, deliberately, so it can be restarted elsewhere) and then download it. An admin token can
  already run any command through post-actions, so this adds nothing a holder of one cannot do; what it must
  not allow is a read-only token or a browser session minting an admin token, which is closed.
- A login in flight while the password changes can finish just after the other sessions were ended; it holds a
  session for the old password until it idles out. The window is the length of one password check.
