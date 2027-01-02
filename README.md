# neolabs-go

Shared Go foundation of the NeoLabs apps (NeoAgent, NeoRouter, NeoCloud, NeoRecall). One implementation of each protection and building block, used by every app, so the four share the same behaviour and the same security baseline.

| Package | What it gives you |
|---|---|
| `account` | the account lifecycle: password reset, email confirmation and change, re-authentication, data export (JSON or zip, redaction), deletion (ordered erase steps, files and sessions after commit, last-admin guard), session lists; HTTP handlers apps mount on their own paths |
| `authpages` | the browser pages account emails link to |
| `userid` | account ids that are numbers in one app and UUIDs in another |
| `secretbox` | AES-256-GCM sealed secrets at rest (`enc:v1:` layout) |
| `sessionx` | sessions on a SQLite store: express-session compatible signed cookies, or bearer tokens |
| `passhash` | bcrypt hashes, random tokens, SHA-256 token digests, constant-time compare |
| `secheaders` | baseline security headers and an ordered CSP builder |
| `apperr` | client-facing error type (HTTP status, message, stable code, optional details and `RetryAfter`) |
| `publicerr` | middleware stripping technical failure detail from non-admin API responses (flat and nested error envelopes) |
| `httpx` | JSON helpers, unified error envelope (`WriteError`), `RequestID`, `Drain`, `LogFailures`, `Compress`, `NewServer`, CORS, origin guard, API case guard, panic recovery |
| `health` | standard `/health/live`, `/health/ready`, `/health`, `/ready`, and `/api/version` probe handlers |
| `webclient` | shared Flutter web SPA (`/app/`) and static landing (`/`) handler with no-store bootstrap rules and head script injection |
| `landing` | redirects signed-in `/` visitors to `/app/?from=landing` with `/?home=1` escape hatch |
| `ratelimit` | fixed-window limiter with draft-6 `RateLimit-*` headers and customizable `OnLimit` error writer |
| `lockout` | per-account throttling for sensitive confirmations (password, 2FA) |
| `pwpolicy` | shared password strength and acceptance policy |
| `totp`, `webauthnx`, `qrlogin`, `pairing`, `oauthlogin`, `oauthclient` | 2FA/TOTP, WebAuthn passkeys, QR sign-in, phone pairing, external OAuth2 login, and OAuth2 API client |
| `servicemail` | SMTP & NeoRouter-mailbox transactional email sender with NeoLabs HTML templates |
| `neorouter` | an app's connection to a NeoRouter: device sign-in, the server connection in `NEOROUTER_*`, what the router offers per role, and the client for models, embeddings, images, web search and cloud sandboxes |
| `ssrf` | outbound HTTP client that only reaches public addresses |
| `runtimecfg` | data directories (0700), private files (0600), `.env` loading, `HardenProcess` (umask), locked `AcquirePIDFile`, `NewLogger` |
| `dbx` | SQLite (pure Go, FTS5), writer/reader pools, new databases in incremental vacuum, `user_version` migrations, `MigrateWithSnapshot`, `BaselineSteps` |
| `storekeep` | storage upkeep an app declares: age rules for log-like tables (batched deletes, env overrides), newest-N backup rotation, returning free SQLite pages (incremental vacuum; one quiet, space-checked compaction for older databases) |
| `diskspace` | free and total bytes of a file system |
| `dbx/cryptdb` | the same database encrypted at rest (pure Go, Adiantum), encrypting a plaintext one on first open |
| `filebox` | Versioned AES-256-GCM authenticated whole-file/stream sealing with magic headers |
| `realtime`, `wsgate`, `wsclient` | Socket.IO v4 / Engine.IO v4 server and bounded WebSocket gateway/client |
| `telemetry` | product statistics for NeoAnalytics: manifest-checked counters, snapshots, lifecycle steps and error classes, a resettable anonymous installation id, the browser script and client relay, API usage by feature group |
| `telemetry/manifest` | the `neoanalytics.yaml` format and its checks, shared with the NeoAnalytics server |
| `agent` | in-product assistant loop: tools grouped in topics, write calls held for the user's approval, typed chat UI elements |
| `agent/host` | the assistant's HTTP side: one conversation per person, background runs, long-poll events, approvals, one-time secrets, a pluggable store and label catalogs (the server half of neolabs_flutter's `NeoAgentSession`) |
| `testkit` | test helpers that never touch a real data directory |
| `cli` | app CLI building blocks: `--json` setup event stream, terminal output and prompts, port probes, command list |
| `cli/envfile` | `.env` read/edit with atomic private (0600) writes |
| `cli/service` | per-user service: launchd agent, systemd user unit, Windows logon task, detached fallback |
| `cli/release` | release channels, version order, Ed25519-signed manifests, verified HTTPS downloads, safe zip extraction, tag-based release lookup, and invocation-aware launcher refresh |
| `cli/update` | find, verify and unpack the signed runtime, switch to it and roll back |
| `cli/oauthcli` | command-line OAuth sign-in: PKCE browser flow with a loopback redirect, device-code polling |
| `googleauth` | access tokens from Google Application Default Credentials files (service account JWT or authorized user), no SDK |
| `llm/...` | shared LLM provider contract, streaming, retries, Anthropic/OpenAI/Google/Ollama/Codex/OpenAI Images clients |

Compatibility with the existing Node servers is tested with vectors generated from the Node implementations (sealed values, cookie signatures, bcrypt hashes, helmet and rate-limit captures).

## Shared installers and GitHub Actions

Apps keep their identity, setup configuration, data migrations and release asset build steps in their own repositories. They use `cli/release` for signed runtime updates and launcher replacement, `scripts/install-cli.sh` for the whole bootstrap installer (each app's `install.sh` only names itself), and `scripts/select-release-asset.sh OWNER/REPO stable|beta ASSET_PREFIX` for bootstrap CLI downloads. The selector checks version tags directly so a stale GitHub release-list response does not pin an installer to an older build.

The reusable Go and Flutter setup actions live in `.github/actions/setup-go` and `.github/actions/setup-flutter`. App workflows should reference these actions by an immutable commit SHA.

`.github/actions/build-macos-app` builds the universal Flutter app for macOS and checks that it runs on Apple silicon and Intel. Mac jobs pick their runner with `runs-on: ${{ vars.MAC_RUNNER || 'macos-26-intel' }}`. GitHub's Apple silicon machines build faster, but a job can wait many minutes for one; to try them, set the organization variable `MAC_RUNNER` to `macos-26` instead of editing every workflow.

```bash
go vet ./... && go test -race ./...
```

Licensed under AGPL-3.0, like the apps that use it.
