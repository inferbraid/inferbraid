# InferBraid Core {{VERSION}}

## Install

- Linux AMD64 binary: `inferbraid-{{VERSION}}-linux-amd64`
- SHA-256 checksum: `inferbraid-{{VERSION}}-linux-amd64.sha256`
- OCI image: `ghcr.io/inferbraid/inferbraid/core:{{VERSION}}`
- Image digest asset: `core-image-{{VERSION}}.digest`

```bash
sha256sum -c inferbraid-{{VERSION}}-linux-amd64.sha256
chmod +x inferbraid-{{VERSION}}-linux-amd64
./inferbraid-{{VERSION}}-linux-amd64 version
docker pull ghcr.io/inferbraid/inferbraid/core@{{IMAGE_DIGEST}}
```

Use the [deployment guide](https://github.com/inferbraid/inferbraid/blob/{{VERSION}}/docs/quickstart.md)
to start Core, open the embedded Dashboard, and publish your first model route.
For split Kubernetes deployment, see the [Core manifests and credential setup](https://github.com/inferbraid/inferbraid/blob/{{VERSION}}/deploy/core/README.md).

## Scope

The public examples exercise static OpenAI Chat JSON/SSE with mock model
servers. Core also supports third-party L1 Match/Filter and L2 Filter/Score
through Protobuf over local Unix sockets. Mock results do not establish
real-model compatibility or production SLOs. This is a public artifact
release, not a production certification.

See the [architecture overview](https://github.com/inferbraid/inferbraid/blob/{{VERSION}}/docs/architecture.md),
[plugin developer guide](https://github.com/inferbraid/inferbraid/blob/{{VERSION}}/docs/plugins.md),
and [security policy](https://github.com/inferbraid/inferbraid/blob/{{VERSION}}/SECURITY.md).
