# Core prerelease drill

English | [简体中文](prerelease.zh-CN.md)

Prerelease tags only run read-only checks. The workflow never logs in to a
registry, creates a release or runs anonymous public verification for them.
Only the owner may issue a new final tag. Do not rerun historical workflows
from before this guard. Run `python3 -B scripts/tests/test_release_channel.py`
offline to check routing and replay.

## Local signing request

Use a fresh clean checkout of the approved commit, isolated Docker and a
Linux amd64 host. Require Go 1.26.0, Node 22.22.0, npm 10.9.4, Syft 1.38.0,
Python 3.11+, curl, sha256sum and Docker Buildx with OCI index support in
docker save. Record exact builder, base image, package sources and tool
checksums. The Alpine tag and packages can change. Compare independent
builds and review licenses and vulnerability findings before approval.
Run the [release gates](../CONTRIBUTING.md#public-core-releases) including
both API baselines. This drill alone cannot qualify a release.

```bash
set -eu
export VERSION=v0.1.0-alpha.2 IMAGE_REPOSITORY=local/inferbraid-drill
(cd dashboard && npm ci && npm run build)
make artifacts-core
scripts/check-release-artifacts.sh
INFERBRAID_PUBLIC_DRILL_ARTIFACT_DIR=dist scripts/verify-public-release.sh
make artifacts-image
scripts/prepare-prerelease.sh
```

Retain the exact output directory. Rebuilding SBOMs can change timestamps
and identifiers. The image inventory and Dashboard lockfile inventory cover
different scopes. The archive manifest digest, image config ID, compressed
file checksum and any registry digest are distinct.

**Stop before distribution.** The repository supplies no verified publisher
trust root. Release and security owners must independently approve the
publisher, subject, issuer, root version, validity and rotation procedure.
Bind the source commit and all assets by signing SHA256SUMS through that
approved service. Retain the detached signature and verification evidence.
Reject missing, expired, revoked or unapproved identities even with a valid
signature. Never bootstrap trust from an attached key.

## Independent installation and replay

After verifying the signature and authorized identity out of band, use a
fresh isolated daemon and the approved checkout. Set D to the absolute
download directory and export VERSION as the approved prerelease.

```bash
set -eu
(cd "$D" && sha256sum -c SHA256SUMS)
chmod +x "$D/inferbraid-$VERSION-linux-amd64"
INFERBRAID_PUBLIC_DRILL_ARTIFACT_DIR="$D" scripts/verify-public-release.sh
docker load -i "$D/inferbraid-core-image-$VERSION.tar.gz"
id=$(sed -n 's/^imageId=//p' "$D/core-image-$VERSION.buildinfo")
test "$(docker run --rm --network none --pull=never "$id" version)" = "$VERSION"
installed=$(mktemp)
docker run --rm --network none --pull=never --entrypoint /bin/cat "$id" /usr/local/bin/inferbraid > "$installed"
cmp "$installed" "$D/inferbraid-$VERSION-linux-amd64"
```

The owner must verify the remote tag commit and use create-only prerelease
publication with Latest explicitly disabled, no registry aliases and no
edits or replacement uploads. Serialize manual operations. On a collision
or timeout stop and compare the REST release JSON against the **original
approved directory including signature files**. Check Latest separately.

```bash
python3 scripts/check-prerelease-replay.py "$VERSION" "$D" < release.json
```

Only an exact match permits a no-op. Missing digests, drafts, differences
and lookup failures require owner review. Never retry by overwriting.
