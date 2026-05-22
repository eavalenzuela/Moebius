# Release Signing Runbook

This runbook operationalises Moebius release artifact signing. It is the prerequisite
for tagging `v1.0.0`: until it is complete, `keys/release.pub` is a placeholder, the
release workflow skips Ed25519 signing, and the agent self-update path fails closed
(refuses to stage unsigned binaries).

It covers the two open security items:
- **I8 — release signing pipeline operationalisation** (real keypair, `keys/release.pub`, server registration)
- **§2.10 — CI release signing key isolation** (protected GitHub Environment scoping the private key)

> These steps require maintainer-only access to the GitHub repository settings, GitHub
> Actions secrets, and the management server. They cannot be performed in CI or by an
> automated agent — run them yourself.

---

## Background: how signing works

Two independent signing mechanisms run in `.github/workflows/release.yml`:

1. **Container images** are signed with **cosign keyless** (Sigstore / OIDC). This needs
   no secret — it uses the workflow's `id-token: write` permission and works today.
2. **Agent artifacts** (`.tar.gz`, `.exe`) are signed with **Ed25519** via `tools/sign`,
   gated on the `RELEASE_SIGNING_KEY` secret. If the secret is unset, the step prints a
   warning and exits 0 (artifacts ship unsigned). **This is the part that needs setup.**

Key formats produced by `tools/keygen`:
- **Private key** → raw 64-byte Ed25519 key written to `release.key` (consumed by `tools/sign`).
- **Public key** → base64-encoded, written to `keys/release.pub` (committed to the repo).

The GitHub secret is the **base64 encoding of the raw private key file**. The workflow
decodes it (`base64 -d`) to a temp file and passes it to `tools/sign -key`.

---

## Step 1 — Generate the keypair (offline)

Run on a trusted workstation, **not** in CI:

```bash
go run ./tools/keygen -out-pub keys/release.pub -out-priv release.key
```

This overwrites the `keys/release.pub` placeholder with the real base64 public key and
writes the raw private key to `release.key` (mode 0600).

**Handle `release.key` as a secret.** It is the root of trust for agent auto-update.
Do not commit it. `release.key` should already be ignored — confirm with
`git check-ignore release.key`; if it is not ignored, add it to `.gitignore` before
proceeding. Store the private key in a password manager / HSM / secrets vault as the
durable backup. If it is lost, you must re-key and re-register; if it leaks, anyone can
forge agent updates.

## Step 2 — Commit the public key

```bash
git add keys/release.pub
git commit -m "release: real Ed25519 release signing public key"
```

Verify the placeholder text is gone (`grep PLACEHOLDER keys/release.pub` returns nothing).

## Step 3 — Register the public key on the management server

The agent fetches the signing public key from the server during update verification, and
the server verifies uploaded file signatures against registered keys. Register the public
key as a signing key (via the signing-keys API / admin UI).

> **Format check:** `server/api/signingkeys.go` parses public keys as **PEM**
> (`parseEd25519PublicKeyPEM`), while `keys/release.pub` holds the **base64 raw** key. If
> the server rejects the base64 form, wrap the key as a PKIX PEM block before registering.
> Confirm the accepted format against `signingkeys.Create` for your server version, and
> note the returned `key_id`.

## Step 4 — Create the protected GitHub Environment (§2.10)

Scope the signing key so only the tag-triggered release workflow can read it.

1. **Repo → Settings → Environments → New environment**, name it `release`.
2. Add protection rules:
   - **Deployment branches and tags:** restrict to the tag pattern `v*` (and/or required reviewers).
   - Optionally add **required reviewers** so a human approves each signed release.
3. **Add the secret to the environment** (not as a repo-wide secret):
   - Name: `RELEASE_SIGNING_KEY`
   - Value: `base64 < release.key | tr -d '\n'`  (copy the output)
4. **Bind the signing job to the environment.** In `.github/workflows/release.yml`, add
   `environment: release` to the `build-agent` job so the secret is only injected there:

   ```yaml
   build-agent:
     name: Agent (${{ matrix.os }}/${{ matrix.arch }})
     runs-on: ubuntu-latest
     environment: release          # scopes RELEASE_SIGNING_KEY to this job
     strategy:
       ...
   ```

   (This workflow edit is the only code change in this runbook; the rest is repo settings.)

## Step 5 — Dry-run with a release candidate

Before the real tag, validate the whole pipeline end-to-end:

```bash
git tag v1.0.0-rc.1
git push origin v1.0.0-rc.1
```

Confirm in the resulting GitHub Release / workflow run:
- The "Sign artifacts with Ed25519" step **did not** print the "skipping" warning.
- Each artifact has a matching `.sig` and `.sha256` file.
- `cosign verify` succeeds against the pushed `moebius-{api,scheduler,ui}` images.
- An agent built from the rc can verify and apply an update signed with this key
  (exercises the server-registered public key from Step 3).

Verify a signature locally:

```bash
go run ./tools/keygen >/dev/null 2>&1  # (skip — just for reference)
# Using the committed public key (base64-decode to raw, then ed25519.Verify over the SHA-256 digest)
```

Delete the rc tag/release once validated.

## Step 6 — Tag the release

```bash
git tag v1.0.0
git push origin v1.0.0
```

The release workflow builds, signs, pushes images, and publishes the GitHub Release.

---

## Checklist

- [ ] Keypair generated offline; `release.key` backed up to a secrets vault, never committed
- [ ] `keys/release.pub` updated (no `PLACEHOLDER`) and committed
- [ ] Public key registered on the management server (`key_id` recorded)
- [ ] `release` GitHub Environment created with `v*` tag restriction
- [ ] `RELEASE_SIGNING_KEY` added as an **environment** secret (not repo-wide)
- [ ] `environment: release` added to the `build-agent` job in `release.yml`
- [ ] `v1.0.0-rc.1` dry-run: artifacts signed, images cosign-verified, agent update verified
- [ ] rc tag/release cleaned up
- [ ] `v1.0.0` tagged

## Rotation & incident response

To rotate (scheduled or after suspected compromise): generate a new keypair (Step 1),
register the new public key on the server **alongside** the old one, update
`keys/release.pub` and the environment secret, cut a release signed with the new key,
then retire the old key on the server once all agents have updated. See
`docs/KEY_ROTATION.md` for the canonical rotation procedures.
