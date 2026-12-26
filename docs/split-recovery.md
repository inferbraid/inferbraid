# Split CP cold start and recovery

Experimental local procedure for Beta.1. Merged mode is unchanged.

## When the gate applies

Without recovery flags the CP checks for an empty logical Store twice. The only allowed bootstrap object is the initial operator registry, validated by binding the configured operator. This permits starting sibling CPs before creating runtime state. A read error or an unrecognized row cannot establish emptiness. Provision new empty Stores separately. Do not point an existing deployment at a newly created empty database.

**Every subsequent cold start with state needs independent evidence**, including planned restarts, replica additions and rollbacks. A restored Store cannot distinguish these cases. An unverified CP returns 503 on Admin `/readyz`, control exchange, credential delivery and writes. Authenticated management reads remain available for inspection. Control `/healthz` reports liveness only. Keep routing on the Admin readiness probe. Repair offline, then restart. Changing a file or publishing cannot unlock an already blocked process.

## Before changing versions

1. Stop routing to old DPs, drain and isolate old peers and fence all writers. Keep both the authority and target frozen through verification and listener startup. Never replace a running CP's Store. For planned maintenance preserve a consistent independent copy of the known-current authority **before** stopping or replacing it. For disaster recovery use the surviving authoritative history. Never designate the recovery target or an alias of it as the witness source.
2. Provision a unique current generation from a deployment controller outside the rollback domain. Give the witness and CP the same value through protected configuration. Invalidate previous generations, stop old witnesses and remove stale sockets. Rotate the trust root and issue new leaf certificates when isolating old peers. Use one currently valid self-signed PEM CA. The witnessed CP pins its TLS configuration until restart.
3. Protect the witness executable, source DSN file, checkpoint, CA and generation independently of the target. Use absolute paths, regular 0600 files and 0700 directories with trusted ancestors. Only the trusted launcher may create the socket. Expose only the socket to the CP, for example through a read-only mount. Do not expose it to DPs. The launcher must authenticate the source and verify its currency. The Store opener can perform schema migrations, so use an isolated compatible authority copy. Never run it against an unverified path.
4. Prepare one checkpoint per CP from the independent frozen authority before repairing the target. The checkpoint expires after five minutes. Reconcile the target offline using independently verified evidence. Matching the revocation watermark alone cannot recover deleted CallerKeys. If evidence is missing, stop and obtain a current authority.

```sh
# Trusted launcher. Set GROUP, EPOCH, CA, SOURCE_FILE, POINT and SOCK externally.
inferbraid recovery --action checkpoint --source-file "$SOURCE_FILE" \
  --release-group "$GROUP" --generation "$EPOCH" --tls-ca "$CA" --checkpoint "$POINT"
# After offline reconciliation, run in a separate process.
inferbraid recovery --action witness --source-file "$SOURCE_FILE" \
  --release-group "$GROUP" --generation "$EPOCH" --checkpoint "$POINT" --socket "$SOCK"
```

Wait for the socket. Add these flags to the existing CP command, retaining its TLS, Store, identity and security options.

```sh
inferbraid serve --mode cp --release-group "$GROUP" --tls-ca "$CA" \
  --recovery-generation "$EPOCH" --recovery-socket "$SOCK" "$@"
```

The witness consumes the file before listening and handles one random challenge. It rereads the source against the saved checkpoint. The CP checks the group, generation, age, CA file digest, committed revision and plan digest, release gate watermark, complete effective revocation snapshot and Store-wide CallerKey generation and digest including disabled rows. No CallerKey rows is distinct from a deletion marker. It rereads target state before enabling service. A failed attempt requires fresh evidence. Verify readiness, new sessions, applied plans and fresh proofs before routing. No old admission carries over.

The Unix socket and external configuration form the trust boundary. The nonce prevents replay of a recorded response. It cannot prove source independence, enforce a monotonic generation across hosts or fence concurrent writers. The deployment must provide these guarantees and a trustworthy clock. The check covers cold start, not live database replacement or full backup integrity. Existing deployment manifests require separate witness provisioning before restarting a populated CP. This procedure does not establish production recovery or availability.

## Upgrading a pre-receipt CallerKey Store

An older final Delete left a `{}` generation marker and no row at that generation. Keep the marker unchanged, even when no keys remain. Use the same independent checkpoint and witness procedure above. Upgrade requires an exact match of the marker, generation and all remaining rows, including disabled keys. The CP only reads them. An absent marker with retained rows, a malformed row or a divergent copy fails verification.

The marker cannot prove which key was deleted. Offline catch-up still requires a conditional deletion receipt. If a backup predates that legacy deletion, keep it isolated and obtain a complete consistent copy of the frozen authority. Never synthesize a receipt or replay a guessed Delete.
