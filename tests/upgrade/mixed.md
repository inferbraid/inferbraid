# B2.1 split-process compatibility probe

English | [简体中文](mixed.zh-CN.md)

## Candidate matrix after the cold-start gate

**Both split directions passed on fresh SQLite.** A is B1. B overlays the #56 test branch P (including #52) on A. Each direction ran once with separate processes, disposable mTLS identities, a static caller and a loopback mock. Only the control link was interrupted. Cells show inference HTTP status / additional upstream calls. Readiness matched HTTP status. Times start after an exchange was dropped and readiness failed.

| CP / DP | Connected | +6 s | +31 s | Reconnect 1 | Reconnect 2 |
| --- | --- | --- | --- | --- | --- |
| A / B | 200 / 1 | 503 / 0 | 503 / 0 | 200 / 1 | 200 / 1 |
| B / A | 200 / 1 | 503 / 0 | 503 / 0 | 200 / 1 | 200 / 1 |

Both applied the published plan. In sessions 1/2/3, DP refresh minima were 0/1/2 and admission proof watermarks were 1/2/2, with admission generation 1. The markers revoked unused credentials. These samples do not bound continuous exposure or prove a populated Store restart.

From the repository root use trusted local commits and cached dependencies. The temporary commit ID depends on Git metadata. Compare its tree and the printed integration binary hashes. Keep the merge local.

```bash
A=8cc75db7442c91ef9c81dce1d3721a67588185b1
P=7e8dc3e8e9d01cb812987ce4c3c9fbb3415dde2c
T=$(git merge-tree --write-tree "$A" "$P")
test "$T" = 4fefac13679ba1535b2ab4709ba8731ebcae1ffc || exit 1
B=$(git commit-tree "$T" -p "$A" -p "$P" -m 'Local B2.2 mixed process drill')
tests/upgrade/mixed.sh "$A" "$B"
```

```text
Go 1.26.12 darwin/arm64
B local commit aab1265c9f896be6b773b508a12b6d15eeb190b1
A sha256=e44f1c5f2ddd99ba33b04597899cc2af504c6edb7e26112d321a84c1e321862b
B sha256=3daf891d2e4cf5693cf2632b57adf0f61fb2e35911670223abc3c74effca43a6
```

### Compatibility by interface

| Surface | Evidence and decision |
| --- | --- |
| CP/DP wire and errors | The table covers sync, admission and isolation for the shared plan only. Require `split-ingress@v1`. The older rejection probe below saw `split_ingress_required` even after Apply. Exclude such DPs from traffic. |
| Go and plugin wire | No A/B changes under `sdk/` or `api/`. The two integration helpers built separately. External Go consumers, plugin RPC versions and independent plugin binaries were not cross-tested. |
| Configuration and leases | Keep the shared plan and pinned plugin implementations. The [Redis drill](../../examples/plugins/redis-rate-limit/README.md#migration) used sequential clients of one build. Renewal and release left RPM charged. Legacy key formats cannot coexist. |
| Admin and UI | Earlier browser and HTTP evidence below covers a shared UI build and selected errors. No browser run on A/B or independent UI version skew. |
| Store | No schema delta in this pair. The [manual PG16 cutover](cp-cutover.md) used an earlier pair with a frozen witness. Neither schema downgrade nor automatic failover was exercised. |

### Admin evidence by build

With B1 `932dd405` and its overlay with P (tree `b604f29a`), both UI/Admin directions used the same dashboard tree `e27d8808` and JS build. Independent Chrome contexts, temporary SQLite, synthetic roles and a mock model covered reader delete and cross-scope denial (403), draft edits and stale revision reload (412), disabled collection (503) and split gRPC status (501). Log-page 501/503/404 hints used injected responses. The original 50-row page returned cursor 1 and skipped ID 1.

Only pagination was retested with B1 `1a35aff292b8fcf1340885ef271c933a4c9cab2b` and its overlay with P (tree `8e81f81c471bbee17f0c6f31abdcf268f7f9da48`). Both directions reused that UI. With fixed scope and time bounds, IDs 51–2 yielded cursor 2, then ID 1 ended the list. The 50 + 1 rows matched a single 51-row read. Cross-namespace or cross-group cursor reuse returned 403. Sequential B1 → overlay → B1 on one SQLite telemetry database resumed the same window and cursor over HTTP in fresh sessions, with no new upstream calls after seeding. **Restart at page one for a pre-fix cursor of 1.** It can still return 200 with an empty page. This excludes PostgreSQL pagination, automatic cursor repair and the later rollup change in A.

### Upgrade and rollback order

1. Expand readers before enabling new writes. Keep the Store readable by both builds and retain a consistent independent authority copy. Verify Admin permissions, error handling, cursors and plugin configuration on the common subset.
2. Warm a compatible replacement DP first. Verify its session, plan and floors, then [isolate and drain](../../deploy/upgrade/README.md) the predecessor at ingress. Before **any** populated split CP cold start, including rollback, isolate peers and fence writers. Keep source and target frozen through verification and startup. Use a fresh external generation, trusted CA and one independent source witness per CP. Require Admin `/readyz` 200, fresh admission and request probes before routing. Management reads and control health alone are insufficient. A legacy CallerKey deletion can support an exact witnessed copy. Without a deletion receipt obtain a complete current copy instead of guessing a replay.
3. Switch Admin clients within the verified contract. Retain outgoing plugins for in-flight work and lease cleanup. In either direction across Redis formats stop admissions, maintain renewal until drain, wait for all leases and at least 60 seconds from last admission, verify empty keys and switch all clients together. Never flush keys. Enable new features only after all serving hosts support them. Contract schema only after the rollback window closes and old CPs are offline.
4. For rollback first publish a new compatible revision. Stop incompatible writes, return Admin and plugins to the shared contract, then restore compatible CPs under the same witness gate and replace DPs with verified drain. Preserve the latest Store, revocations, CallerKey and admission floors. Stop if the old reader or gate cannot honor them. Actual fleet rollback and final adjacent releases remain unverified.

## Earlier development pair with the B1 ingress gate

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
