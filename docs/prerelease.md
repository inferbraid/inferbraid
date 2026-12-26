# Core prerelease drill

English | [简体中文](prerelease.zh-CN.md)

Prerelease tags only run read-only checks. The workflow never logs in to a
registry, creates a release or runs anonymous public verification for them.
Only the owner may issue a new final tag. Do not rerun historical workflows
from before this guard. Run `python3 -B scripts/tests/test_release_channel.py`
offline to check routing and replay.

## Read-only GHCR preflight

Before tagging, the release owner can run **Core GHCR preflight** from
Actions on main with a final version such as `v1.0.0`. Only a fresh manual
dispatch is accepted. The job uses read-only permissions and checks the
fixed `ghcr.io/inferbraid/inferbraid/core` package with the Actions token
and independently without credentials. Inspect both results. A skipped job
provides no evidence.

Except as described below, both paths require a readable tag listing and an explicit
`MANIFEST_UNKNOWN` for the requested version. A conflict or inconclusive
result stops the check. A 401, 403 or generic 404 cannot establish that the
package is missing. Have the owner check package existence, public visibility
and Actions access before considering separate provisioning. Success proves
neither push access nor independent signing and does not reserve the tag.
Run `python3 -B scripts/tests/test_ghcr_preflight.py` offline.

## v1.0.0 exception

The owner approved an unsigned release for this version only. Only an anonymous
**token** HTTP 401 may substitute for anonymous GHCR access in preflight.
Authenticated package listing and explicit version absence remain mandatory.
The publisher uses its existing login to pull the pushed digest and compare
the image ID and executable before creating the release. The clean verifier
anonymously downloads all eleven assets, checks them against the publishing
job's checksum output, loads the archive and repeats the binary comparison
and mock drill. Other versions keep anonymous GHCR verification.

Only the SHA-256 pinned public Beta.2 third-party source bundle is reused.
The package job checks both Alpine package inventories, Go dependencies,
Dashboard lockfile and recipes before sealing. Stop on drift and review
updated corresponding sources before issuing a tag. See the
[installation and verification steps](../deploy/core/RELEASE_NOTES.v1.0.0.md).

## Final tag permissions and race limits

The owner must independently confirm all of the following before issuing a
final tag. Missing authorization disables publishing.

- Set the repository variable `RELEASE_OWNER_ID` to the approved numeric
  GitHub account ID. Restrict variable changes, tag creation and workflow
  changes to trusted maintainers. Require reviewed commits and tag rules
  blocking movement, deletion and bypass. The protected-ref flag alone
  cannot prove those rules. Older tagged workflow definitions remain a risk.
- Grant the workflow access to an existing readable GHCR package and
  exclusive permission to publish version tags. Verify overwrite protection
  or enforce a single writer externally. Unknown package visibility stops
  publication, including first-time provisioning.
- The write job accepts only the original owner's first attempt. It checks
  the live peeled commit, releases including drafts and registry manifest
  before pushing, then checks again against the pushed digest before
  create-only publication with `--verify-tag --latest=false`. Latest remains
  a separate owner decision. Never replay the job.

The read-only package job checks the build commit and compares the executable
copied from a stopped Linux amd64 container against the tested binary. It
passes the artifact ID and manifest SHA256 through job outputs. The manifest
binds the run, attempt, commit, version, platform, image name and ID, binary,
checksum, build metadata and image archive. The writer requires an exact
file set and matching bytes before loading. It repeats the stopped-container
comparison and checks the tag's image ID with the push configuration immediately
before pushing. Use fresh isolated runners and an exclusive Docker daemon.
This protects the handoff within one trusted workflow. A compromised builder
can change both outputs and files. Independent signing remains required except for v1.0.0.

These checks cannot lock GitHub and GHCR together. Concurrent external writes
between checks can still race. On any uncertain push, partial draft or late
conflict, stop and have the owner reconcile the tag, digest, assets and Latest.
Never automatically overwrite, delete or resume. Read-only builds and disabled
checkout credential persistence reduce exposure. The write job still trusts
the reviewed tagged publisher, artifact and Actions. Require independent
supply-chain approval before tagging.

## Local signing request

Use a fresh clean checkout of the approved commit, isolated Docker and a
Linux amd64 host. Require Go 1.26.12, Node 22.22.0, npm 10.9.4, Syft 1.38.0,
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
