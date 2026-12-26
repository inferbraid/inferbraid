# Core offline candidate · v1.0.0-rc.1

English | [简体中文](core-candidate.zh-CN.md)

**Release highlights.** Keep the same OpenAI Chat model name while changing its destination. Try a failed backend and restore routing through Admin. Check an offline upgrade from v0.1.0-beta.2 before retiring the old installation. This identifier belongs to a local evaluation package only. No GitHub release or production acceptance is implied.

| Scope | Candidate boundary |
| --- | --- |
| Linux amd64 Core binary | Pending independent reproduction. One merged process, SQLite, built-in API key and Chat, synthetic loopback HTTP only. |
| Core image | Optional offline identity check only. Container deployment requires separate evidence. |
| Kubernetes Operator | Independent module and release, excluded. |
| Split CP/DP, PostgreSQL, HA, external plugins and delegated scheduling | Experimental here. No mixed-version or live migration claim. |
| Production | Closed. Missing target identity and supply chain verification, real engines and ingress, recovery and revocation drills, capacity, seven-day soak and 30-day pilot evidence. No performance claim. |

See [features and production gates](features.md#production-acceptance), [listener and flag reference](quickstart.md) and [Admin API](../api/admin/v1/openapi.yaml). Keep unsigned rows excluded. A failed Core drill keeps the previous Beta baseline. Stop expansion on failure and repeat affected checks after any package change.

## Offline installation

Use a disposable Linux x86_64 machine, unprivileged account, Bash, GNU coreutils, Node 22 and matching npm. Reserve loopback ports 18080, 19090 and 18081 exclusively. Disable outbound access and use a clean environment without proxies, credentials or Node overrides. No source checkout, registry, Go or production keys are needed.

Run from the unpacked package root. Require an independently trusted SHA-256 for SHA256SUMS covering both binaries, build metadata, guides, example, lockfiles and an isolated npm-cache populated for this lock with the same npm. Reject missing or extra untrusted files. Compare both build commits to the approved package inventory. Checksums alone cannot establish provenance.

```bash
set -euo pipefail
umask 077
test "$(uname -sm)" = 'Linux x86_64'
read -r -p "Trusted SHA256SUMS digest: " digest
[[ "$digest" =~ ^[a-f0-9]{64}$ ]]
printf '%s  SHA256SUMS\n' "$digest" | sha256sum -c -
sha256sum -c SHA256SUMS
rc=v1.0.0-rc.1
beta=v0.1.0-beta.2
work=$(mktemp -d /tmp/inferbraid.XXXXXXXX)
echo "$work"
for v in "$beta" "$rc"; do
  f="dist/inferbraid-$v-linux-amd64"
  grep -Fx "version=$v" "$f.buildinfo"
  grep -Fx 'platform=linux/amd64' "$f.buildinfo"
  read -r -p "Trusted $v commit: " commit
  [[ "$commit" =~ ^[a-f0-9]{40}$ ]]
  grep -Fx "commit=$commit" "$f.buildinfo"
  install -m 0700 "$f" "$work/"
done
cp examples/node/{candidate.mjs,package.json,package-lock.json} "$work/"
cp -R npm-cache "$work/cache"
(
  cd "$work"
  npm ci --offline --ignore-scripts --no-audit --no-fund --cache "$work/cache"
  node candidate.mjs
)
```

## Expected trace and recovery

The [driver](../examples/node/candidate.mjs) checks both version strings before creating private state. It generates separate disposable Admin and caller secrets. The mock distinguishes two pools by upstream model. Each SDK line requires exactly one mock call with retries disabled.

1. **clean** starts a fresh candidate. Admin writes drafts, previews and publishes A. Committed and applied revisions must match with admission enabled. OpenAI Node 6.15.0 returns 200 A. Editing the route with If-Match still returns A before publication.
2. Publish B against the current baseline. Expect 200 B, then injected 503 B. Publish a fresh route to A against B and expect a third distinct admitted revision and 200 A. This restores policy without replaying historical selections or undoing revocations.
3. **source** installs Beta.2 separately and confirms 200 A. Freeze mutations and drain before shutdown. Preserve the entire stopped directory including SQLite sidecars and key material. **upgrade** opens a copy with the candidate. **fallback** opens another pristine copy with Beta.2 after candidate shutdown. Both must admit the original revision and return 200 A. Expect PASS and stopped processes.
4. This cold fallback requires zero intervening writes or revocations. Never open upgraded files with Beta.2. On divergence, uncertain shutdown or missing revocation evidence keep traffic isolated. Do not restore a stale snapshot. On failure preserve sanitized stage, HTTP status, revisions, package hashes, times and corrections outside the install. Check ports, permissions and versions, then repeat from scratch. Never export state or tokens.

## Optional image and uninstall

Only with a checked archive and matching image buildinfo on an isolated local Docker daemon, verify the image ID and version offline. Loading can replace local tags. Use a fresh daemon and dispose of it afterwards.

```bash
info="dist/core-image-$rc.buildinfo"
grep -Fx "version=$rc" "$info"
docker load -i "dist/inferbraid-core-image-$rc.tar"
image=$(sed -n 's/^image=//p' "$info")
id=$(docker image inspect --format '{{.Id}}' "$image")
grep -Fx "imageId=$id" "$info"
test "$(docker run --rm --pull=never --network none "$id" version)" = "$rc"
```

After recording results verify the three ports are free. If interrupted, stop only your remaining drill processes and confirm exit first. Remove only the temporary installation including dependencies, data and secrets. Retire the input bundle separately per retention policy.

```bash
[[ "$work" =~ ^/tmp/inferbraid\.[[:alnum:]]{8}$ ]]
rm -rf -- "$work"
test ! -e "$work"
```
