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
  spec: { version: string }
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
  releaseGroup: string
  baseRevision: string
  selections: ResourceSelection[]
}

export interface PreviewResponse {
  plan: unknown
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
}

export interface ReleaseGroupStatus {
  releaseGroup: string
  desiredRevision: string
  converged: boolean
}

export interface Status {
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
