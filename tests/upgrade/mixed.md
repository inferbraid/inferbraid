# B2.1 split-process compatibility probe

English | [简体中文](mixed.zh-CN.md)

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
