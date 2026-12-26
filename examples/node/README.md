# Trace an OpenAI Chat request

English | [简体中文](README.zh-CN.md)

Use Node 22+ and the locked OpenAI SDK 6.15.0. The example prints only the status and host request ID. It disables retries. Run the self-contained check from the repository root.

```sh
npm ci --prefix examples/node --ignore-scripts --no-audit
INFERBRAID_NODE_E2E=1 go test ./tests/e2e -run '^TestNodeSDK$' -count=1
go test ./internal/app -run '^TestCancelledStreamFinishesPinnedLease$' -count=1
```

The first test publishes a synthetic Entry with a temporary SQLite store and random loopback listeners. A local reverse proxy sets the virtual Host and injects a forged ID. Wrong Host (404) and wrong key (401) cause zero inference calls. Each accepted request reaches the mock exactly once. The stream tests also negotiate gzip and check that a clean HTTP EOF before `[DONE]` fails SDK iteration even after HTTP 200. Discard partial answers. Do not automatically replay a request that reached the upstream. The SDK reads the response header via `.withResponse()` or `APIError.headers` and cancels after the first content delta. The separate lease test cancels a pinned stream after a release and checks upstream shutdown, original owner finish and drain.

## Use a local published Entry

In Models → Quick connect, check the listener and use Verify release when authorized. Verify release checks the committed revision in the same group and both declaration revisions. Application requires an explicit current converged=true. False means not converged. Missing evidence leaves application unknown. Set the public scheme and port with `VITE_DATA_BASE_URL` at Dashboard build time. A listener name alone cannot supply them. Use a concrete Entry host and prefix, then append the SDK's `/v1`. For a local OpenAI Chat Entry with API key authentication, prefix `/sdk` and port 18080, map `127.0.0.1 chat.example.test` in the local hosts file or local DNS. Use a synthetic local caller key only.

```sh
export INFERBRAID_BASE_URL=http://chat.example.test:18080/sdk/v1
export INFERBRAID_MODEL=mock-gpt INFERBRAID_KEY=configured-e2e-key
node examples/node/chat.mjs
node examples/node/chat.mjs --stream --cancel
```

For 404, check DNS, TLS name, port, prefix and proxy Host forwarding. Preserve the response X-Request-ID, disable SSE buffering and propagate disconnects. For 401, check the Entry's authentication method. Never send an Admin token. In Logs → Execution evidence, use namespace, release group and request ID. Attempt ID is optional. Unmatched hosts have no authorized Entry context. Missing evidence cannot establish a revision. Explain simulates supported stages and skips external scoring.

Plugin Center → Manage declarations reads one authorized version and its impact per scope. Recheck dependencies after a conflict. Only approved schemas with a known deny policy allow editing. Discard edits restores local state. Deleting an unused draft requires permission and its revision. Ask a separate publisher to review the preview. The execution and impact views require corresponding Admin support. Local mock tests do not establish production readiness.

## Four-hour functional gate

Run once on the integration candidate after `npm ci` above. This uses the merged publication fixture with a new temporary SQLite database, loopback listeners, a trusted synthetic Entry and a test request lease. It does not measure production throughput.

```sh
report="$(mktemp -d)/sdk"
echo "$report/summary.json"
INFERBRAID_SDK_DURATION=4h INFERBRAID_SDK_REPORT="$report" \
  go test ./internal/app -run '^TestNodeSDKSoak$' -count=1 -timeout=4h10m
```

One serial JSON, complete SSE and canceled SSE triplet is scheduled per second. Complete streams must return the expected content, stop reason and terminal `[DONE]`. At least 99.9% of scheduled complete streams must succeed. Each abort must stop the upstream and enter request lease OnFinish within 5 seconds, measured separately on the same host. Every request must reach the upstream exactly once and finish its lease. The report checkpoints every 60 cycles and retains up to 20 failure samples containing only sequence, mode and reason. Require a successful command and `passed_4h` with at least 14,400 cycles. Short durations such as `3s` yield at most `smoke_only`. A running checkpoint cannot establish success.
