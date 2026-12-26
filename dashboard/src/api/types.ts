/**
 * Hand-written Admin DTOs matching api/admin/v1 (OpenAPI + Go types).
 * Prefer regenerating from ../api/admin/v1/openapi.yaml when a generator is wired;
 * until then keep field names and semantics aligned with that contract.
 */

export type SourceKind = 'api' | 'crd' | string

export interface Source {
  kind: SourceKind
  externalId?: string
  generation?: string
}

export interface ResourceMeta {
  namespace: string
  name: string
  uid?: string
  revision: string
  source: Source
}

export interface PluginMount {
  mountId?: string
  active: string
  carrier?: string
  config?: unknown
  failurePolicy?: string
  timeoutMillis?: number
}

export interface EntrySpec {
  releaseGroup: string
  listener: string
  host: string
  pathPrefix: string
  matchMode: string
  sessionHeader?: string
  protocol: PluginMount
  primaryAuth?: PluginMount
  authPipeline?: PluginMount[]
  observerPlugins?: PluginMount[]
}

/** AuthMode is declaration-level (alongside EntrySpec fields on PUT). */
export type EntryAuthMode = 'public' | 'trusted'

export interface EntryWrite extends EntrySpec {
  authMode?: EntryAuthMode
}

export interface CallerKeyMetadata {
  id: string
  subject: string
  attrs?: Record<string, string>
  allowedModels?: string[]
}

export interface Entry {
  meta: ResourceMeta
  spec: EntrySpec
  authMode?: EntryAuthMode
  callerKeys?: CallerKeyMetadata[]
}

export interface RouteTarget {
  pool: string
  weight: number
}

export interface StagePipeline {
  match?: PluginMount[]
  filter?: PluginMount[]
  select?: PluginMount[]
  admit?: PluginMount[]
  failover?: PluginMount[]
  score?: PluginMount[]
  pick?: PluginMount[]
  postSchedule?: PluginMount[]
}

export interface ModelRouteSpec {
  model?: string
  routeKey?: string
  operationId: string
  targets: RouteTarget[]
  requestAdmitPipeline?: PluginMount[]
  l1Pipeline: StagePipeline
  requiredCapabilities?: string[]
}

export interface ModelRoute {
  meta: ResourceMeta
  entryId: string
  spec: ModelRouteSpec
}

export interface Endpoint {
  id: string
  generation: string
  address: string
  selectable: boolean
  exclusionCode?: string
  capabilities?: Record<string, string>
}

export interface DiscoverySpec {
  bindingId?: string
  definitionRevision: string
  maxStalenessMillis?: number
}

export interface BackendPoolSpec {
  kind: string
  protocol: PluginMount
  upstreamModel?: string
  credentialRef?: string
  upstreamAuth?: string
  capabilities?: Record<string, string>
  staticEndpoints?: Endpoint[]
  discovery?: DiscoverySpec
  metricsCollectors?: PluginMount[]
  l2Pipeline: StagePipeline
}

export interface BackendPool {
  meta: ResourceMeta
  spec: BackendPoolSpec
}

export interface PluginVersion {
  meta: ResourceMeta
  spec: {
    version: string
    category?: string
    carrier?: string
    implementationId?: string
    stages?: string[] | null
    requiredCapabilities?: string[]
    optionalCapabilities?: string[]
    permissions?: string[]
    configSchemaVersion?: string
    carrierProtocol?: string
    labels?: Record<string, string>
  }
}

export interface BuiltinPluginInfo {
  name: string
  version: string
  category: string
  runtime: string
  key: string
  stages?: string[]
  publishable?: boolean
  state?: string
  note?: string
  displayName?: string
  description?: string
  schemaStatus?: string
  sensitivePolicy?: string
  configSchema?: Record<string, unknown>
  implementationId?: string
  carrierProtocol?: string
}

export interface CredentialWrite {
  /** Write-only text. AdminClient encodes its UTF-8 bytes for the Admin API. */
  material: string
  metadata?: Record<string, string>
}

export interface CredentialVersion {
  version: string
  status: string
  maskedMetadata?: Record<string, string>
}

export interface Credential {
  meta: ResourceMeta
  versions: CredentialVersion[]
}

export interface CallerKeySpec {
  subject: string
  attrs?: Record<string, string>
  allowedModels?: string[]
  allowedEntries?: string[]
  keyPrefix?: string
  enabled: boolean
  expiresAt?: string
  description?: string
}

export interface CallerKey {
  meta: ResourceMeta
  spec: CallerKeySpec
}

export interface CallerKeyWrite {
  subject?: string
  attrs?: Record<string, string>
  allowedModels?: string[] | null
  allowedEntries?: string[]
  enabled?: boolean
  expiresAt?: string
  description?: string
  secret?: string
  rotate?: boolean
}

export interface CallerKeyWriteResponse extends CallerKey {
  secret?: string
}

export interface Issue {
  code: string
  resource?: string
  fieldPath?: string
  stage?: string
  message: string
}

export interface ResourceSelection {
  namespace: string
  kind: string
  name: string
  revision: string
}

export interface PreviewRequest {
  requestId: string
  releaseGroup: string
  baseRevision: string
  selections: ResourceSelection[]
}

export interface PreviewResponse {
  expiresAt?: string
  previewRef?: string
  plan?: unknown
  issues: Issue[] | null
  diff?: ReleaseDiff
}

export interface ReleaseDiff {
  baseRevision?: string
  candidateRevision?: string
  selected?: ResourceSelection[]
  added?: string[]
  changed?: string[]
  removed?: string[]
  summary?: string
}

export interface ReleaseRequest {
  previewRef: string
  requestId: string
  releaseGroup: string
  baseRevision: string
  selections: ResourceSelection[]
}

export interface ReleaseMemberStatus {
  instanceId: string
  sessionGeneration: string
  prepared: boolean
  appliedRevision?: string
}

export type ReleaseState =
  | 'Accepted'
  | 'Validated'
  | 'Warming'
  | 'Committed'
  | 'Converged'
  | 'Failed'
  | 'Superseded'
  | string

/** Read-only projection of a coordinator release status event. */
export interface ReleaseStatusEvent {
  status: string
  at: string
  reason?: string
}

export interface Release {
  id: string
  requestId: string
  releaseGroup: string
  baseRevision: string
  candidateRevision: string
  planDigest: string
  state: ReleaseState
  issues?: Issue[]
  members?: ReleaseMemberStatus[]
  /** Dashboard-only aggregate projected at the HTTP boundary. */
  memberSummary?: string
  /** Optional detail fields returned by GET /admin/v1/releases/{id}; plan bytes are never returned. */
  committedAt?: string
  history?: ReleaseStatusEvent[]
  selections?: ResourceSelection[]
}

export interface ReleaseGroupStatus {
  releaseGroup: string
  desiredRevision: string
  converged?: boolean
}

export interface Status {
  applied?: boolean
  appliedRevision?: string
  releaseGroups?: ReleaseGroupStatus[] | null
  /** Legacy split Admin status fields. */
  releaseGroup?: string
  committedRevision?: string
  converged?: boolean
}

export interface Snapshot {
  version: string
  redacted: boolean
  resources: unknown
}

export interface ExplainRequest {
  namespace: string
  entryId: string
  path: string
  model?: string
}

export interface ExplainResponse {
  revision: string
  trace: unknown
  stub?: boolean
  message?: string
}

export interface APIError {
  code: string
  message: string
  status: number
  issues?: Issue[]
  requestId?: string
}

export const ErrorCodes = {
  Unauthorized: 'unauthorized',
  Forbidden: 'forbidden',
  InvalidArgument: 'invalid_argument',
  Conflict: 'conflict',
  PreconditionMismatch: 'precondition_mismatch',
  DependencyUnsatisfied: 'dependency_unsatisfied',
  Unavailable: 'unavailable',
  NotFound: 'not_found',
} as const

export type ResourceKind = 'entry' | 'route' | 'pool' | 'credential' | 'plugin'

export interface ListedResource {
  kind: ResourceKind
  meta: ResourceMeta
  /** Display identity when the Admin meta.name omits a version. */
  displayName?: string
  summary: string
}

export interface TelemetryStatus {
  enabled: boolean
  driver?: string
  reason?: string
}

export interface TelemetryOverviewSummary {
  totalRequests?: number
  successRequests?: number
  error4xx?: number
  error5xx?: number
  inputTokens?: number
  outputTokens?: number
  totalTokens?: number
  reportedUsageCount?: number
  missingUsageCount?: number
  avgLatencyMs?: number
  avgTtftMs?: number
}

/** Percentiles are only reported for windows of 24h or less (sample of recent logs). */
export interface TelemetryLatency {
  sampleSize?: number
  p50LatencyMs?: number
  p95LatencyMs?: number
  p50TtftMs?: number
  p95TtftMs?: number
  exact?: boolean
}

/** One automatic time bucket; ts is unix ms or an RFC3339 timestamp. */
export interface TelemetryTimeseriesPoint {
  ts: number | string
  requests?: number
  errors?: number
  inputTokens?: number
  outputTokens?: number
  avgLatencyMs?: number
  avgTtftMs?: number
}

/** Top-10 ranking row. `key` is the Admin contract field; aliases keep fixtures compatible. */
export interface TelemetryTopEntry {
  key?: string
  name?: string
  routeKey?: string
  subject?: string
  poolId?: string
  requests?: number
  errors?: number
  totalTokens?: number
  avgLatencyMs?: number
}

export interface TelemetryOverview {
  summary: TelemetryOverviewSummary
  /** Omitted for windows longer than 24h; only mean values are meaningful there. */
  latency?: TelemetryLatency
  timeseries?: TelemetryTimeseriesPoint[]
  topModels?: TelemetryTopEntry[]
  topSubjects?: TelemetryTopEntry[]
  topPools?: TelemetryTopEntry[]
}

/** One bounded failed attempt; derived from the compact attemptFailures JSON array. */
export interface TelemetryAttemptFailure {
  poolId?: string
  failureKind?: string
}

/** Host-side bounded failure count and classifications attached to a log row. */
export interface TelemetryAttemptsSummary {
  /** Admin contract field (failureCount). */
  failureCount?: number
  failureKinds?: string[]
  /** Legacy/demo aliases kept for adapters that predate the Admin contract. */
  attempts?: number
  failedAttempts?: number
  failures?: TelemetryAttemptFailure[]
}

export interface TelemetryRequestLog {
  id: number
  tsUnixMs: number
  requestId: string
  releaseGroup?: string
  instanceId?: string
  namespace?: string
  entryId?: string
  listener?: string
  routeKey?: string
  operationId?: string
  poolId?: string
  endpointId?: string
  subject?: string
  statusCode?: number
  result?: string
  failureKind?: string
  attempts?: number
  /** Compact bounded JSON array of { poolId, failureKind }; never raw errors or URLs. */
  attemptFailures?: string
  attemptsSummary?: TelemetryAttemptsSummary
  stream?: boolean
  durationMs?: number
  ttftMs?: number
  /** reported / partial / missing / not_applicable; NULL tokens stay distinct from 0. */
  usageAvailability?: string
  usageSemantics?: string
  inputTokens?: number | null
  outputTokens?: number | null
  totalTokens?: number | null
}

export interface TelemetryLogPage {
  items: TelemetryRequestLog[]
  nextCursor?: number
}

export interface TelemetryCallerKeyStat {
  subject: string
  requests?: number
  errors?: number
  totalTokens?: number
  lastSeenAt?: string
}

export interface TelemetryCallerKeyStats {
  window: string
  items: TelemetryCallerKeyStat[]
}

export interface ReleaseHistoryItem {
  id: string
  requestId?: string
  releaseGroup: string
  baseRevision: string
  candidateRevision: string
  planDigest: string
  state: string
  committedAt?: string
  selections?: ResourceSelection[]
}

export interface ReleaseHistoryList {
  releaseGroup: string
  items: ReleaseHistoryItem[]
  nextCursor?: string
}

export interface RevocationRecord {
  versionId: string
  kind: string
  cancelInFlight?: boolean
  watermark: number
  revokedAt: string
  /** Optional audit fields added in v1; older backends omit them. */
  createdAt?: string
  createdBy?: string
  reason?: string
}

export interface RevocationList {
  releaseGroup: string
  watermark: number
  records: RevocationRecord[]
}

export interface RevocationRequest {
  requestId: string
  releaseGroup: string
  kind: 'credential' | 'plugin' | string
  versionId: string
  cancelInFlight?: boolean
  /** Optional bounded reason; createdBy is derived from the authorized token subject. */
  reason?: string
}

export interface Revocation {
  id: string
  watermark: string
}

export interface ProbeUpstreamRequest {
  poolName?: string
  kind?: 'external' | 'self_hosted' | string
  endpoint?: string
  credentialRef?: string
  upstreamAuth?: string
  probePath?: string
  timeoutMs?: number
  authHeader?: string
}

export interface ProbeUpstreamResponse {
  ok: boolean
  probeOrigin: string
  statusCode?: number
  latencyMs?: number
  models?: string[]
  modelCount?: number
  truncated?: boolean
  errorCode?: string
  message?: string
}

export interface ExecutionScope { namespace: string; releaseGroup: string; requestId: string; attemptId?: string }
export interface ExecutionPage {
  items: Array<ExecutionScope & {
    revision?: string; stage?: string; phase?: string; implementation?: string; implementationId?: string
    version?: string; result?: string; observedUnixMs: number; durationUs: number | null
  }>
  sourceVersion: string
  asOfUnixMs: number
  retentionMs: number
  watermarkUnixMs: number | null
  dropped: number | null
  truncated: boolean
  reason?: string
}
export interface PluginImpact {
  baseline?: string
  inUse: boolean
  items: Array<{ kind: string; name: string; version: string; path: string; change: string }>
}
