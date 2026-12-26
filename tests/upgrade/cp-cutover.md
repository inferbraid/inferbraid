# B2.2 · Manual CP and PostgreSQL cutover

[简体中文](cp-cutover.zh-CN.md)

Run from the repository root with the two trusted local commits, cached Go dependencies and a local Docker daemon with `postgres:16`. This selects only `TestCPCutover`. The script adds the checkout's drivers to a temporary overlay and removes both loopback containers on exit.

```sh
tests/upgrade/recovery-admission.sh --cp-cutover 932dd405c1fcbbc9b53a081acbc5536fd971dfcd 176cf741fd5fdff2700bab3895f65ba3bc3e32b6
```

## Manual recovery steps and observations

1. Freeze changes and isolate ingress. Confirm the previous CP cannot restart or write. Disable its dedicated database login and verify existing sessions have ended. Stop if any writer remains unaccounted for. Here the only CP was killed immediately after K1 deletion (204) and marker 2 (202). At +164 ms the child had exited by SIGKILL and PostgreSQL showed NOLOGIN and zero sessions. Both old DPs were explicitly stopped before recovery.
2. Keep the surviving authoritative source frozen. Secure its checkpoint outside the target, including group, generation, trusted CA, committed plan, revocations and CallerKey history. Restore a consistent dump to a separate isolated instance. Use the original wrapping key and trusted certificates. At +278 ms the frozen dump covered revocation watermark 2 and CallerKey generation 3. The source checkpoint state remained unchanged through the exercise.
3. Provide a fresh one-shot witness from the frozen source for each CP start (private Unix socket directory 0700, checkpoint lifetime five minutes). Keep ingress closed if the source is unavailable or evidence disagrees. At +667 ms an earlier 1/2 copy on the target had readable Admin status and control health 200, but readiness, Admin mutation, control exchange and a direct DP request returned 503 with zero upstream calls. Stop the rejected CP and DP.
4. Verify the confirmed copy against the independent checkpoint before enabling the new writer. At +1041 ms readiness was 200, retrying marker 2 returned 2, and a new marker advanced to 3 with the same plan and CallerKey point. After any new write, keep the old source fenced. Switching back requires a new freeze and a verified copy of the latest authority.
5. Reopen traffic only after fresh sessions, matching plan digest, revision, admission and watermarks, and direct probes. At +1449 ms the two restarted DPs had sessions 1 → 3 and 2 → 4, each at watermark 3. Each rejected deleted K1 (401, zero calls) and accepted static K2 (200, one call). Total mock calls were four including two initial K1 probes.

This PostgreSQL 16.16 sample used synthetic identities, manual process and role fencing, and logical dump/restore. The fixture administrator retains access. Deployment must separately control all writers, restart policies, secrets, ingress and routing. No automatic election, host or source loss, replication, continuous service, RTO/RPO or capacity was tested.

- Overlay tree `f03a47596b35a7fa67d6c6131568a3091277e994`
- Test tree `8fc88181a1c336b93ed226beb21f72773f32e3ac`
- Binary SHA-256 `531329070a35e28626b31826803470d7bfcdf013dd39743dedb76806118eea7e`
