# Queue routing comparison

English | [简体中文](engine-comparison.zh-CN.md)

## Offline contract

The [vLLM 0.10.2 metrics reference](https://docs.vllm.ai/en/v0.10.2/design/metrics.html) defines `vllm:num_requests_waiting` as a gauge of waiting requests. This version anchors the synthetic format only. No engine image has been qualified. Use one nonnegative integer series per replica. Zero is valid. The adapter also accepts the underscore alias. Ambiguous series withdraw the metric.

The default collector samples every 5 s. Age starts at host batch start, independent of arrival or engine refresh cadence. Expiry is exclusive at 15 s. Each lookup requires the same pool view, endpoint ID and generation. A completed vLLM round withdraws mapped samples for failed or timed-out scrapes. A canceled round publishes nothing and prior samples retain their original expiry.

Run from the repository root with Go 1.26.12.

```sh
go test -count=1 ./internal/dataplane/pipeline -run '^TestOfflineEngineComparison$'
go test -count=1 ./tests/e2e/full -run '^Test(EngineLoadGateway|ExternalProtobufScorerThroughAdminRelease)$'
```

The fixture holds L1, two endpoints, 64 request IDs and weighted Pick constant. Compare equal weights, optional queue Score (1 / (1 + waiting)) and a static equal-score stub. A backlog of 99 on A shifts picks toward B. Equal queues, missing series, timeout, expiry, generation replacement and fractional counts must reproduce baseline picks exactly. The separate mock gateway tests cover engine selection and external protobuf Score independently. Required capability gaps reject preparation. Required scorer failures close the request.

## Linux gateway comparison

Run `bash scripts/test-a4-engine.sh` with Go 1.26.12 and Docker. The script builds the standalone A2 stream-score module in a temporary directory, adds a test-only RPC receipt and runs a network-isolated Linux container. A missing test, skipped fixture or missing receipt fails the script.

One gateway publishes three revisions against the same mock pair with fixed L1, candidate IDs, generations, equal static weights and top-two weighted Pick. Each arm sends 32 identical synthetic Chat inputs. The baseline has no scorer, the builtin reads queues of 99 and 0, and the UDS scorer prefers A. The test checks each host-generated request seed against the selected target and exactly one upstream call. Only the external arm must produce one matching RPC receipt per request with both candidates and no attributes. Counts vary with host IDs. This verifies development-mode RPC wiring with simulated engines. Receipt I/O excludes this fixture from timing comparisons.

The development catalog uses host-approved configuration fields and mount scope. After the three arms, the fixture stops the required scorer and checks HTTP 503, failure evidence and zero inference calls. It then submits the original static declaration versions through preview and admission, including the route's zero-weight target. One more request must follow weighted Pick on a new revision while the scorer remains down.

### Reuse the unmodified scorer

```sh
out="$(mktemp -d)/plain"
bash scripts/test-a4-engine.sh --plain "$out"
```

Pass a new absolute output directory. This mode builds the generated A2 module unchanged with GOWORK disabled and no receipt code. Both modes require a matching completion marker and a passing Linux test. For each external request the host must record exactly one gRPC Score call and successful return. The two control arms and restored revision require zero such calls. The default mode additionally verifies the scorer's candidate checks and receipt file.

Only after the checks pass does the script copy the tested binary to `$out/stream-score`, compare its bytes and print the Linux architecture and SHA256. Archive that file and digest together. On matching Linux architecture, verify the digest and start `"$out/stream-score" -socket "$out/score.sock"` in a private directory owned by the process user (0700). Configure the gateway for that socket and `stream-score@v1` with `{"preferredId":"a","weight":1}` for the fixture IDs. Rebuild and recheck on a different architecture. This produces an unsigned development artifact. Trust approval and real engine measurements remain pending.

Before changing directories, set `PLUGIN="$out/stream-score"` using the absolute output path from plain mode. Follow the [A4 replay input guide](../tests/perf/p1/A4.md) to pin `pluginVersion` and `pluginDigest` (`sha256:` followed by the printed hex digest) in the external inventory. Use the same file for all three jobs. The receipt build is ineligible. Input checks alone do not verify deployment or the eight-hour run.

## Host evidence

Join private attribution records by revision, request, attempt and mount where applicable. One `engine_lookup` summarizes the oldest fresh sample or first failed lookup, with metric, source, endpoint, generation and age in milliseconds when known. Withdrawal age dates the withdrawal. Missing means no matching key. Neither fact proves a timeout. `score_skipped` records an empty or degraded optional stage. Other stages may still contribute. `target_selected` identifies the chosen generation before transport. Keep plugin claims separate. Never infer fallback from scores or dropped records.

The host checks two source keys per candidate (maximum 512) under one read lock. Publication uses the existing bounded nonblocking buffer after unlocking. No dynamic candidate fields or external signal protocol.

Restricted execution queries retain their existing projection and scope. Only a trusted host collector can read signal name, source, age and endpoint generation from the private buffer. A lookup endpoint may differ from the selected target.

## Pending real experiment

Use [TestP1Replay](../tests/perf/p1_driver_test.go) with [frozen jobs](../tests/perf/p1/README.md) against each separately configured gateway. The driver does not provision replicas. Pin two identical GPUs, engine image digest, model revision, verified metric units and cadence, L1 and candidate generations. Use a separately built static scorer without the test receipt. Compare balanced and one-sided backlog at 60% and 90% of common sustainable capacity. Repeat fault cases. Archive raw latency, throughput, errors, queue skew, GPU utilization and attribution drops. No performance or production claim until paired runs and guardrails pass. Restore static routing with a new revision.
