# Split Core deployment

InferBraid supports three process modes:

- `--mode=merged` keeps the I-01 single-process deployment.
- `--mode=cp` starts Admin HTTPS plus the mTLS ControlSync and CredentialDelivery endpoints.
- `--mode=dp` starts only the inference listener and connects to one or more comma-separated control-plane URLs.

Control-plane and data-plane identities are fixed at startup with
`--service-id`, `--release-group`, `--tls-cert`, `--tls-key`, and `--tls-ca`.
The control plane also requires a persistent `--wrapping-key-file`. Data-plane
mode does not parse or open `--store`.

Use PostgreSQL or MySQL for replicated control planes. SQLite remains a
single-control-plane development option even though integration tests use
separate SQLite connections to exercise process and reconnect boundaries.

Admin REST and the internal services use separate listeners. Admin REST uses
the bearer permission model in addition to mTLS. ControlSync and
CredentialDelivery use the authenticated runtime identity and connection
generation. The Admin gRPC schema exists, but its network transport remains an
explicit I-02 stub at `GET /admin/v1/grpc-status`; REST is the supported split
deployment transport in this build.

The manifests are templates. Replace the example image, DSN, certificates,
wrapping key, and bearer token through your secret-management system.
