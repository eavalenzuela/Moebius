# Changelog

All notable changes to Moebius are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added
- `version_drift` alert condition: alerts when devices report an agent version different from the latest published (non-yanked) version on a release channel.
- Alert notification cooldown: per-rule `cooldown_minutes` (default via `ALERT_COOLDOWN_SECONDS`, 30 min) stops a persistent condition from re-notifying on every scheduler tick.
- Webhook HMAC signing: optional `webhook_secret` on alert channels adds an `X-Moebius-Signature: sha256=<hex>` header so receivers can authenticate alerts.
- Stale-device offline marking: the scheduler now flips devices `online → offline` when they miss check-ins for `DEVICE_OFFLINE_AFTER_SECONDS` (default 300).
- `moebius-agent checkin`: trigger an immediate check-in from the local CLI.
- `moebius-agent verify`: offline Ed25519 signature verification of a file (`--file`, `--sig`, `--key`), replacing the previous stub.
- `exec` job payload accepts optional `working_dir` and `env`.
- Windows agent: package inventory (registry Uninstall hives), hardware inventory (CPU/RAM/fixed disks/NICs), and disk-space pre-flight checks (previously unimplemented stubs).

### Changed
- Agent poller adds ±10% jitter to the poll interval, backs off exponentially (up to 10×) after consecutive check-in failures, and bounds each check-in request to 60s.
- Agent HTTP clients gained timeouts (enrollment request timeout; TLS-handshake and response-header timeouts on the mTLS client).
- `exec` jobs set a kill delay so timed-out commands with orphaned children cannot hang the job goroutine.
- Check-in marks dispatched jobs in one batched UPDATE instead of one query per job.
- Prometheus metrics `agent_checkins_total`, `jobs_enqueued_total`, `jobs_completed_total`, and `job_duration_seconds` are now actually recorded.

## [1.0.0] - Unreleased

<!-- TODO: set the release date when tagging v1.0.0. -->

First stable release. Moebius is a FOSS device management platform (agent + server,
written in Go) for managing Windows and Linux endpoints at scale over a poll-based,
mTLS-authenticated architecture.

### Added

#### Agent
- Poll-based agent (30s interval) shipping heartbeat + delta inventory and receiving jobs; no inbound connections to managed devices.
- mTLS enrollment with single-use, time-limited, optionally-scoped enrollment tokens and automatic certificate provisioning.
- Certificate lifecycle: renewal before expiry, revocation handling, and re-enrollment on expired/revoked certs.
- Job executor for `exec` (shell with timeout), package management, file transfer, and agent self-update job types.
- Customer Device Mode (CDM) — end-user-controlled sessions that gate when jobs execute, enforced on the agent.
- Agent self-update with Ed25519 + SHA-256 verification, staged install, and automatic rollback on post-restart failure.
- Local web UI (loopback-only) and local CLI (`run`, `status`, `cdm`, `install`, `uninstall`, `verify`, `logs`, `version`).
- Cross-platform: Linux (systemd) and Windows (service), amd64 and arm64.

#### Server
- REST API server (Go/Chi) with API-key and OIDC authentication and full RBAC enforcement.
- Inline job dispatch on agent check-in (no message bus).
- Leader-elected scheduler (PG advisory lock): cron-scheduled jobs, alert-rule evaluation, stuck-job requeue/timeout, and expired-token reaping.
- Multi-tenancy with full data isolation via `tenant_id` on every table.
- Predefined roles (Super Admin, Tenant Admin, Operator, Technician, Viewer) plus composable custom roles, scoped across tenant/group/tag/site/device.
- Device, group, tag, and site management; inventory store and query API; live agent status.
- Chunked file transfer with SHA-256 verification and Ed25519 signatures (verified server-side at upload completion and refused on download if unverified).
- Alert rules (offline detection, version drift, custom conditions) with email/webhook notifications.
- Append-only audit log with DB-enforced immutability and an `audit_write_failures_total` metric.
- Per-tenant resource quotas (devices, queued jobs, API keys, file size) with global defaults and per-tenant overrides.
- Embedded SQL migration runner; bootstrap admin via `create-admin`; `generate-ca` and `migrate` subcommands.
- Prometheus metrics, structured logging, and liveness/readiness health endpoints.

#### Web UI
- React (Vite + TypeScript) SPA: device list with live status/search/filter, device detail, job creation/monitoring, file transfer, scheduled jobs, alert configuration, and user/org management.

#### Deployment & Release
- Docker Compose (self-hosted, Caddy TLS) and Kubernetes/Helm chart (SaaS) deployment paths.
- CI: lint, vet, race-enabled unit tests with coverage, integration tests (PostgreSQL), format check, UI lint/build, and cross-build matrix.
- Release pipeline on `v*` tags: cross-compiled agent artifacts (tarball/exe + SHA-256), multi-arch server and UI images pushed to GHCR, cosign keyless image signing, Ed25519 artifact signing, and a GitHub Release.

### Security
- Full STRIDE threat model (`docs/THREAT_MODEL.md`) and a security validation pass (`docs/SEC_VALIDATION.md`, `docs/SEC_VALIDATION_FINDINGS.md`) covering all stated invariants.
- `govulncheck` reports 0 called vulnerabilities (toolchain pinned to go1.25.9).
- Rate limiting (per-IP, per-tenant, per-agent), privilege-escalation guards on API-key creation, OIDC ID-token verification against JWKS, and cross-tenant scope validation at token creation and enrollment.

### Known limitations
- Release signing requires operationalising the signing key: `keys/release.pub` is a placeholder and `RELEASE_SIGNING_KEY` must be provisioned (see `docs/RELEASE_SIGNING.md`). Until then, release artifacts are unsigned and agent auto-update verification fails closed.
- The web UI has lint/build coverage in CI but no unit tests yet.

[Unreleased]: https://github.com/eavalenzuela/Moebius/compare/v1.0.0...HEAD
[1.0.0]: https://github.com/eavalenzuela/Moebius/releases/tag/v1.0.0
