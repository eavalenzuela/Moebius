# Planned Improvements & Features

Plan for this maintenance pass. Each item is scoped, concrete, and verified with
`go build ./...` / `go vet ./...` / `go test` plus `GOOS=windows go build ./...`
for the Windows-only files.

## Improvements

1. **Implement the `moebius-agent verify` subcommand** — `agent/cmd/agent/main.go`
   currently prints `TODO: signature verification`; replace with real offline
   Ed25519 verification of a file against a base64 signature and a base64 public
   key, matching the `tools/keygen` / `tools/sign` formats.
2. **Windows disk-space pre-flight check** — `agent/executor/diskspace_windows.go`
   fails unconditionally; implement via `windows.GetDiskFreeSpaceEx` so file
   transfers and agent updates work on Windows endpoints.
3. **Windows package inventory** — `agent/inventory/packages_windows.go` returns
   nothing; enumerate installed software from the registry Uninstall hives
   (HKLM 64-bit, HKLM WOW6432Node, HKCU) via `golang.org/x/sys/windows/registry`.
4. **Windows hardware inventory** — `agent/inventory/hardware_windows.go` returns
   an empty struct; collect CPU model (registry), RAM (GlobalMemoryStatusEx),
   fixed drives (GetLogicalDrives + GetDiskFreeSpaceEx), and NICs (shared helper).
5. **Poller resilience** — add ±10% jitter to the poll interval (avoids
   thundering-herd against a recovering server), exponential backoff after
   consecutive check-in failures (capped at 10× interval), and a per-request
   timeout so a hung server cannot stall the loop indefinitely.
6. **Wire up dead Prometheus metrics** — `AgentCheckinsTotal`,
   `JobsEnqueuedTotal`, `JobsCompletedTotal`, and `JobDurationSeconds` are
   defined in `server/metrics` but never incremented; wire them into check-in,
   job creation (API + scheduler), and result submission.
7. **Batch the job-dispatch UPDATE in check-in** — `server/api/checkin.go` marks
   each dispatched job with its own UPDATE (N+1); replace with a single
   `UPDATE ... WHERE id = ANY($3)`.
8. **Alert cooldown** — the scheduler re-fires matching alert rules every tick
   (default 30s), spamming email/webhooks; add a per-rule cooldown (default
   30 min, override via `cooldown_minutes` in the condition JSON).
9. **Harden exec jobs against orphaned children** — set `cmd.WaitDelay` in
   `executeExec` so a timed-out command whose children hold the stdout/stderr
   pipes cannot hang the job goroutine (and its result report) forever.
10. **Agent HTTP client timeouts** — the enrollment client and the mTLS client
    in `agent/cmd/agent/main.go` have no timeouts; add a request timeout to the
    enrollment client and TLS-handshake / response-header timeouts to the mTLS
    transport (body read left uncapped for large file downloads).

## New Features

1. **`version_drift` alert condition** — README advertises version-drift alerts
   but only `agent_offline` exists; alert when non-revoked devices report an
   agent version different from the latest published (non-yanked) version on a
   channel (`channel` in the condition JSON, default `stable`).
2. **Stale-device offline marking** — devices stay `online` forever after their
   last check-in; add a scheduler reaper that flips `online → offline` when
   `last_seen_at` exceeds `DEVICE_OFFLINE_AFTER_SECONDS` (default 300).
3. **`moebius-agent checkin` command** — force an immediate check-in from the
   local CLI (new `agent.checkin` IPC method + `Poller.TriggerNow()`), useful
   when an operator queues a job and doesn't want to wait a poll cycle.
4. **Exec jobs: working directory + environment** — `ExecPayload` gains
   optional `working_dir` and `env` fields applied by the agent executor.
5. **Webhook HMAC signing for alerts** — optional `webhook_secret` on alert
   channels; the notifier signs the JSON payload with HMAC-SHA256 and sends it
   as `X-Moebius-Signature: sha256=<hex>` so receivers can authenticate alerts.
