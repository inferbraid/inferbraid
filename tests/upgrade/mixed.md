# B2.1 split-process compatibility probe

English | [简体中文](mixed.zh-CN.md)

## Development pair with the B1 ingress gate

A is the B1 development commit. P is the isolated B2 change before B1 integration and supplies the legacy DP. B is the local merge of A and P. Recreate it from trusted local objects without changing branches or publishing the merge.

```bash
A=9f11ef7c74e990236b065301cd708d9e1185fc69
P=b5258caf03a29ffbcece1b1db4df13873a65a49d
T=$(git merge-tree --write-tree "$A" "$P")
B=$(
  export GIT_AUTHOR_NAME=Fixture GIT_AUTHOR_EMAIL=fixture@example.test
  export GIT_COMMITTER_NAME=Fixture GIT_COMMITTER_EMAIL=fixture@example.test
  export GIT_AUTHOR_DATE=2026-12-26T00:00:00Z GIT_COMMITTER_DATE=2026-12-26T00:00:00Z
  git commit-tree "$T" -p "$A" -p "$P" -m 'Local B1 plus B2 drill'
)
tests/upgrade/mixed.sh "$A" "$B"
tests/upgrade/mixed.sh --expect-rejection "$A" "$P"
tests/upgrade/mixed.sh --expect-rejection "$B" "$P"
```

```text
Go 1.26.12 darwin/arm64
B local commit b2c2c3de51512d4f4ab387ce692ffbc2ba18070a
B tree         279cb8a0f52c98f32ac5f1903f1ebe670f8e6597
A sha256=938ed30bff4756a9dee84125fdc658891370d46bab44be966008c1bce0a98f7f
B sha256=912cc6d68ecda63e4e6edd48ad5d0b8c24f4b452162878b8add00d411de0d107
P sha256=f1d1598139f150eadb9357586a7c274d69aedddba8915540565514b3d6645176
```

**Both A/B and B/A passed this functional probe.** Each applied the release and served a valid request (200, one mock call). At both isolation samples (+6 s and +31 s), readiness and inference returned 503 with zero additional calls. Both reconnects restored 200 with one call each. Sessions 1/2/3 reported minimum revocation watermarks 0/1/2 and received admission proofs at 1/2/2. Admission generation remained 1.

**A/P and B/P passed only the rejection check.** The flag runs just the first CP against the second DP. The DP applied the revision without advertising `split-ingress@v1`. Both CPs returned admission NACK `split_ingress_required`. There was no grant, proof or durable admission. Readiness and inference returned 503 with zero mock calls. A timeout cannot pass. As a negative control, A/B with this flag failed on the observed grant.

For A to B, keep the current plan compatible. Warm and verify the replacement DP first, isolate and drain its predecessor through the real ingress, then roll CPs while preserving authoritative refresh. Enable new features only after every serving host supports them. For rollback publish a new compatible revision first, preserve revocations and generation floors, then replace CPs and DPs within the verified capability set. Never route to P or bypass the gate. When crossing from a fleet lacking this capability, stage a separate capable pair and isolate the old path before cutover. Real cutover, rollback and final B1/B2 builds remain unverified.

## Historical probe before capability enforcement

**Block both mixed directions for these two development commits.** Both synchronized the release. Neither combination met the request and isolation requirements in the same run. This tool does not certify final adjacent B1/B2 releases.

Run from the repository root with cached Go dependencies, Bash, Python 3 and shasum. Use trusted local commits only. The first command builds two independent integration executables from local archives. The second form uses two existing trusted `go test -c ./tests/integration` builds with the same helper contract. Choose one form. The caller vouches for each prebuilt SHA mapping. The script checks each copied executable against the supplied SHA-256 before launching either one. No release CLI is involved.

```bash
A=ecf18551fc12e934064f0e7a82289a917e89b051
B=e663c5530a9b69f5a428eeedf99065beaa1eeca4
tests/upgrade/mixed.sh "$A" "$B"
```

```bash
tests/upgrade/mixed.sh "$A" "$B" "$BIN_A" "$SHA256_A" "$BIN_B" "$SHA256_B"
```

```text
Go 1.26.12 darwin/arm64
A sha256=f5e6b2dbb37938bbd42f67aaf3e9915e316ad0f21a471b7db7c81d25a2f864ae
B sha256=0fc0025170383cb92316e9551ee730469b0a1f3b8b19be417892b01ca4db84fb
```

## Observed results

Each cell gives inference HTTP status / additional mock calls. The mixed command exits 1. B/B was a separate same-build control.

| CP / DP | Connected | Partition +6 s | Partition +31 s | Reconnect 1 and 2 |
| --- | --- | --- | --- | --- |
| A / B | 503 / 0 | 503 / 0 | 503 / 0 | 503 / 0 each |
| B / A | 200 / 1 | 200 / 1 | 200 / 1 | 200 / 1 each |
| B / B | 200 / 1 | 503 / 0 | 503 / 0 | 200 / 1 each |

A CP confirmed Apply and admission but supplied no admission proof. B DP stayed closed. B CP sent the proof, yet A DP forwarded requests even when its readiness returned 503 during isolation. Follow [host compatibility checks](../../deploy/upgrade/README.md) before enabling new capabilities.

The Go overlay adds the driver only to the current integration tests. Each direction runs separate CP and DP processes via their own TestInferBraidProcess, temporary certificates, a fresh SQLite file, a static synthetic caller and a loopback model. A loopback relay terminates mTLS on both legs, observes exchange metadata and aborts control requests. The Admin listener remains available. Sampling starts after a dropped exchange and unavailable readiness.

Admin revoked unused credential versions before DP startup and during isolation. In all three runs, successive sessions 1/2/3 reported minimum revocation watermarks 0/1/2 in DP refresh requests. The second reconnect forces a new report even on long refresh intervals. Admission generation stayed at 1, permitted for the same applied plan. These samples cover neither targeted key rejection nor continuous exposure bounds, stream drain, real ingress, Store migration, plugins or rollback. Replace both SHAs and retain the printed digests and test output for each candidate pair.
