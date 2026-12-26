# Offline Core prerelease verification

English | [简体中文](prerelease-verification.zh-CN.md)

This optional profile consumes the Linux amd64 bundle format from PR #23
at `1f42ac7b`. It runs independently of the producer and publication workflow.
There is no approved signer in this repository. GitHub identities, public GPG
keys, workflow actor checks and keys from the bundle confer no trust.

## Approval and signing

Release and security owners must independently authenticate a current,
read-only policy directory outside the frozen download. Reject stale policy,
untrusted clocks and incomplete reviews. Pin the verifier and tools separately.
Use OpenSSH with SSHSIG support (tested on 10.5p1) and Python 3.11+.

Use this exact single-space grant syntax (placeholders only). Both UTC
bounds are mandatory. Use one grant per key for the same exact publisher,
matching `[A-Za-z0-9][A-Za-z0-9._@+-]*`. Use ASCII LF-terminated records,
no blank lines or directives. Revocations use the same public key suffix.
An optional printable ASCII comment may follow a key after one space.
Origin fields are exhaustive. Reject duplicate JSON keys at any depth,
including in SBOMs. Build records require unique fields and ASCII LF lines.

```text
PRINCIPAL valid-after="YYYYMMDDHHMMSSZ",valid-before="YYYYMMDDHHMMSSZ" ssh-ed25519 BASE64
```

- `allowed_signers` uses OpenSSH format. Require exact principals, approved
  raw Ed25519 public keys and bounded validity. No wildcard or CA entries.
  Map each principal to its approved issuer and root version during review.
- `revoked` lists revoked public keys, one per line. An empty file requires
  explicit approval. During rotation approve both keys briefly, then revoke
  the old key and remove its grant. Recheck every installation. Verification
  uses current policy, with no historical timestamp exception.
- `origin.json` is a unique-key UTF-8 JSON object. Supply nonempty strings
  `publisher` (principal), `issuer`, `rootVersion`, `builder` (immutable build
  run), `source` (repository and build recipe), `version`, `commit` (40 hex),
  `manifest` (SHA256SUMS SHA-256), `review` (retained review report SHA-256).
  Use lowercase hex and integer Unix seconds for `validAfter` inclusive and
  `validBefore` exclusive. Preserve exact bytes. Independently check the
  report digest and issuer mapping. The verifier binds these claims but
  cannot establish their truth or authenticate policy distribution.

Require the approved service to sign the original SHA256SUMS bytes with
SSHSIG namespace `inferbraid-prerelease-` followed by the lowercase SHA-256
of origin.json. Add only SHA256SUMS.sig. Never execute bundle contents before
the **entire command** succeeds. An SSH success line alone is insufficient.

```sh
python3 -B scripts/tests/test_verify_prerelease.py
python3 -B scripts/verify-prerelease.py "$D" "$POLICY" "$VERSION" "$COMMIT"
```

The test generates disposable keys in a private temporary directory. Retain
exit status, fingerprint, policy, output and tool versions. The verifier
checks the exact nine assets, canonical checksums, metadata and basic
CycloneDX structure. Separately validate SBOM schemas and coverage, archive
blobs, image ID, extracted executable equality and registry digest if used.
Rerun independent builds, API baselines and release gates on the approved SHA.

## Review evidence per build

Record tool and database hashes, freshness, dependency origins and checksums,
license texts, notices, findings and signed dispositions. Include embedded
Dashboard, Go standard library, native image packages and separately shipped
plugins. Use local databases only. Missing evidence blocks approval.

```sh
export GOPROXY=off GOTOOLCHAIN=local CGO_ENABLED=0 GOOS=linux GOARCH=amd64
go list -mod=readonly -deps -f '{{with .Module}}{{.Path}} {{.Version}} {{.Dir}}{{end}}' ./cmd/inferbraid | sort -u
go version -m "$CORE"
(cd dashboard && npm --offline sbom --package-lock-only --sbom-format=cyclonedx)
govulncheck -db "file://$DB" -mode binary "$CORE"
```

Inspect LICENSE and NOTICE in each module directory and lockfile entries
without license or integrity. DB is an absolute extracted Go vulnerability
database path. Scan the original image and npm inventory separately with
approved offline scanners. Keep original SBOM bytes even when regenerating.
