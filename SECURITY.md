# Security policy

## Supported versions

Only the latest published Core release receives security fixes. Pre-release
tags, commit SHAs, and CI artifacts are not supported releases. See the
[architecture guide](docs/architecture.md#current-scope) for the documented
Core scope.

| Version | Supported |
| --- | --- |
| Latest published `v*` tag | Yes |
| Older tags | No; upgrade to the latest tag |
| `dev` / commit SHA / CI artifact | No |

## Reporting a vulnerability

Please **do not** open a public issue, pull request, or discussion for a
security problem. Use GitHub's private vulnerability reporting for this
repository (`Security` → `Report a vulnerability`). If that channel is
unavailable, contact the repository maintainers privately through GitHub and
ask for a security contact; do not paste exploit details in public threads.

Include the affected tag, component, reproduction steps, impact, and any
suggested fix. Redact credentials, tokens, customer data, and private service
addresses. You should receive an acknowledgement within seven days; fix timing
depends on severity and is not a production-support promise.

## Release integrity

Published releases include a binary checksum, build metadata, a versioned OCI
image, and an image digest. Verify the checksum and pull by digest before
deployment. Do not use mutable tags as the only supply-chain evidence.

## Scope boundaries

This project does not accept secrets in source, examples, manifests, or issues.
Use reserved example domains and fake credentials. For the documented external
routing stages, see the [plugin guide](docs/plugins.md); deployment operators
control the trusted catalog and local socket directories.
