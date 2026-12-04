# InferBraid planned upgrade hooks (R-01)

InferBraid does not orchestrate upstream L7 proxies or Kubernetes Gateway API /
EPP. Deployment systems call Admin withdrawals, raise an allocation barrier on
the real ingress, and wait for `InstanceDrained` before stopping a process.

## Ordered rolling subjects

1. **Replacement data plane first**: warm a capacity-ready, plan-compatible DP,
   confirm it admits new traffic, then withdraw the old instance.
2. **Control plane**: roll hosts while retaining authentication, authoritative
   reads, lease renewal, and snapshot delivery. Recover withdrawal state from
   the Store after takeover; never advance on stale session confirmations.
3. **Operator**: new writer generation within remaining endpoint authorization
   TTL; CRD conversion stays readable/writable through the rollback window.
4. **Plugin services**: keep old instances until same-version leases and
   in-flight requests drain. Do not treat a restarted address as continuable
   process state.
5. **Store schema**: expand → migrate → contract. Contract only after the
   rollback window and after old CP binaries are offline.

## Host before capabilities

Mixed fleets must execute the current plan. Enable new capabilities only after
every in-service host supports them and old instances have stopped admitting.
Rollback publishes a **new compatible revision** first; revocation and admission
generation watermarks must not decrease.

## Withdrawal sequence

1. Deployer creates `POST /admin/v1/withdrawals` with operation ID, instance,
   admission generation, ingress coverage, and coverage version.
2. Ingress controller raises the L7 barrier (new requests on keep-alive /
   HTTP/2 included) and waits for already-sent requests to be accepted or
   finished. Unknown send state is never replayed.
3. Ingress submits `handoff` or `isolated` confirmation. Missing coverage
   pauses replacement. Only `handoff` causes CP to issue `Drain`.
4. DP closes local admission, reports `Draining`, then `InstanceDrained` when
   queued/running/unfinished-response/cleanup counters reach zero.
5. Force-cancel after the drain budget is counted separately and is **not**
   lossless. `SIGTERM` without prior handoff and control-plane disconnect are
   also not lossless proofs. `isolated` / termination proofs only clear the
   lost-session Unknown block.

## Package hooks

Go deploy helpers live in this package:

- `RollingPlan` — host-first order and watermark checks
- `WithdrawalHooks` — documented callbacks for Admin/sync wiring
- `SchemaWindow` — expand/migrate/contract with rollback deadline

Core package APIs:

- `internal/control/withdrawal` — durable operations and evidence
- `internal/dataplane/drain` — L7 barrier, in-flight, force-cancel accounting
