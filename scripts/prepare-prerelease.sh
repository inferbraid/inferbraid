#!/usr/bin/env bash
# Prepare a local signing request. Never sign, log in, upload, or edit releases.
set -euo pipefail
cd "$(dirname "$0")/.."
export LC_ALL=C SYFT_CHECK_FOR_APP_UPDATE=false
v="${VERSION:?set VERSION}"
[[ "$v" =~ ^v[0-9]+\.[0-9]+\.[0-9]+-[A-Za-z0-9][A-Za-z0-9.-]*$ ]] ||
  { echo "ERROR: expected a prerelease version" >&2; exit 1; }
[[ "$(node -v)" == v22.22.0 && "$(npm -v)" == 10.9.4 ]] &&
  syft version | grep -Eq '^Version: +1\.38\.0$' ||
  { echo "ERROR: require Node 22.22.0, npm 10.9.4 and Syft 1.38.0" >&2; exit 1; }

binary="inferbraid-$v-linux-amd64"
archive="inferbraid-core-image-$v.tar"
info="core-image-$v.buildinfo"
commit="$(git rev-parse --verify HEAD)"
grep -Fx "commit=$commit" "dist/$binary.buildinfo"
grep -Fx 'go=go1.26.12' "dist/$binary.buildinfo"
grep -Fx 'node=v22.22.0' "dist/$binary.buildinfo"
grep -Fx 'npm=10.9.4' "dist/$binary.buildinfo"
grep -Fx "version=$v" "dist/$binary.buildinfo"
grep -Fx "binary=$binary" "dist/$info"
(
  cd dist
  for file in "$binary" "$archive"; do
    sha256sum "$file" | cmp - "$file.sha256"
  done
)

# Bind the saved single-platform manifest to the local image and executable.
digest="$(python3 - "dist/$archive" "dist/$info" <<'PY'
import hashlib, json, sys, tarfile
from pathlib import Path

with tarfile.open(sys.argv[1]) as tar:
    def read(name):
        return tar.extractfile(name).read()
    manifest, = json.loads(read("index.json"))["manifests"]
    digest = manifest["digest"]
    data = read("blobs/" + digest.replace(":", "/"))
    if digest != "sha256:" + hashlib.sha256(data).hexdigest():
        sys.exit("Invalid archive manifest digest")
    image = json.loads(data)
    for blob in [image["config"], *image["layers"]]:
        content = read("blobs/" + blob["digest"].replace(":", "/"))
        if "sha256:" + hashlib.sha256(content).hexdigest() != blob["digest"]:
            sys.exit("Invalid archive blob digest")
    config = image["config"]["digest"]
    if "imageId=" + config not in Path(sys.argv[2]).read_text().splitlines():
        sys.exit("Archive does not match the built image")
    print(digest)
PY
)"
id="$(sed -n 's/^imageId=//p' "dist/$info")"
[[ "$id" =~ ^sha256:[0-9a-f]{64}$ ]]
run=(docker run --rm --pull=never --network none --platform linux/amd64)
"${run[@]}" --entrypoint /bin/cat "$id" /usr/local/bin/inferbraid | cmp - "dist/$binary"
[[ "$("${run[@]}" "$id" version)" == "$v" ]]

out="dist/prerelease-$v"
mkdir "$out"
cp "dist/$binary" "dist/$binary.sha256" "dist/$binary.buildinfo" "dist/$info" "$out/"
gzip -nc "dist/$archive" >"$out/$archive.gz"
printf '%s\n' "$digest" >"$out/core-image-$v.archive.digest"
syft scan "docker-archive:dist/$archive" -o "cyclonedx-json=$out/image.cdx.json"
(cd dashboard && npm sbom --package-lock-only --sbom-format=cyclonedx) >"$out/dashboard.cdx.json"
(
  cd "$out"
  sha256sum "$archive.gz" >"$archive.gz.sha256"
  sha256sum ./* >SHA256SUMS
  sha256sum -c SHA256SUMS
)
echo "UNSIGNED: $out requires independent verification and approved signing."
