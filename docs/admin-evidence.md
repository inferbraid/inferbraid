# Scoped Admin evidence

English | [简体中文](admin-evidence.zh-CN.md)

Merged and CP read an optional `--admin-grants-file` at startup. Protect the file like the root token and restart to rotate grants. Each row needs a distinct token, subject and nonempty scopes and actions. The same grant applies to bearer requests and sessions. This synthetic example grants log and execution reads.

```json
[{"token":"example-reader","subject":"reader","namespaces":["demo"],"releaseGroups":["blue"],"permissions":["telemetry.logs.read"]}]
```

Enable `--enable-telemetry` in merged mode or on both CP and DP. Check `telemetry.executions` in capabilities. Use the host response ID with `GET /admin/v1/telemetry/executions?namespace=demo&releaseGroup=blue&requestId=example`. An optional exact `attemptId` selects one attempt. Request ID log searches also require both scopes. An unmatched Host yields no scoped event. Never infer a revision from an ID or the current release.

For `GET /admin/v1/telemetry/logs`, keep the time window and filters fixed. Pass `nextCursor` as `cursor` to read IDs strictly below the last displayed ID. The final page omits `nextCursor`. After upgrading from a version that returned the first undisplayed ID, restart from page one. Saved cursors have no version marker and may skip a matching row.

`GET /admin/v1/telemetry/overview` includes both endpoints at millisecond precision. For windows longer than 24 hours, complete minutes use rollups. Partial first and last minutes count only retained log rows. Time or row limits can therefore reduce totals, including to zero, and affect averages, trends and rankings. For full minutes, use a start at `:00.000` and an end at `:59.999`. Daily trend buckets start at the requested origin and assign complete minutes by minute start. Unknown coverage cannot establish zero traffic. The optional `latency.exact` describes percentiles over at most the latest 10,000 matching detail rows, never window coverage. Long windows omit `latency`.

The process-local ring serves up to 256 newest matching facts from 4096 slots over ten minutes. Restart, eviction, queue saturation, clock skew and failed mTLS batches can leave gaps. Observation time comes from the host. Watermark is the latest matching observation. Null drops mean unknown scoped loss. Truncation describes the query limit. Only paired dispatch results have microsecond duration. Missing facts and unreported implementations remain unknown. The host feed uses a nonblocking 1024-record queue and split batches of up to 64. IDs stay out of metric labels.

Append `/impact?releaseGroup=blue` to a plugin version GET. The caller needs plugin, release and dependency reads. The comparison uses the committed group head and immutable selected declarations. Missing baseline means unknown. A hidden dependency blocks disclosure. Referenced drafts block DELETE within the write transaction. Removing a declaration preserves immutable release pins. The catalog describes local CP capability. Check Prepare receipts only for mounted versions. No inventory is inferred for other versions.

Only host-approved schemas with a known deny policy allow generic configuration. Missing, invalid, unapproved and old unmarked schemas are read-only. The generic path limits JSON to 16 KiB, 256 nodes and depth eight, rejects references and scripts, and cannot inject credentials. Use BackendPool credentialRef for upstream authentication. Inline JWT signing secrets are rejected. The separate primary API key path retains write-only normalization. Review existing configurations before upgrading. Unsafe historical declarations may be omitted or denied.

For configured external L1 and L2 mounts the host checks a closed scalar object schema, denies sensitive fields, and matches namespace, release group, resource, mount ID and stage. Signed installations additionally bind the exact compiled config digest and schema. Score weight and optionality belong to the compiler. A development host must explicitly set `configSchema`, `sensitivePolicy: "deny"` and a nonempty `configScopes` array in its local catalog. Each scope includes `namespace`, `releaseGroup`, `resource`, `mountId` and `stage`. See the [offline fixture](../tests/e2e/full/config_policy_test.go). An external catalog entry alone never grants generic Dashboard editing. Keep credentials outside configuration.
