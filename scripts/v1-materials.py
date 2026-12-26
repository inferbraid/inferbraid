"""Revalidate the pinned public third-party sources against the v1.0.0 build."""
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile

SOURCE = "5eb75a8f7c0e9a20901cd5cbe58f1251aa706c60bdfba83a5edb1a0259e56678"
OLD = "v0.1.0-beta.2"
NEW = "v1.0.0"
DIST = Path("dist")


def require(ok, reason):
    if not ok:
        raise ValueError(reason)


def sha(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def check_alpine(root):
    expected = sorted((layer, name, item["directory"], item["commit"], license_id)
                      for item in json.loads((root / "alpine-packages.json").read_bytes())
                      for layer, name, license_id in item["packages"])
    actual = []
    with tarfile.open(DIST / "core.tar") as archive:
        image, = json.load(archive.extractfile("manifest.json"))
        for number, layer in enumerate(image["Layers"]):
            with tarfile.open(fileobj=io.BytesIO(archive.extractfile(layer).read())) as tar:
                for member in tar:
                    if member.name.lstrip("./") != "lib/apk/db/installed":
                        continue
                    data = tar.extractfile(member).read().decode()
                    for entry in data.strip().split("\n\n"):
                        fields = {line[0]: line[2:] for line in entry.splitlines() if line}
                        actual.append((f"apk-{number}", fields["P"], fields["o"] + "-" + fields["V"],
                                       fields["c"], fields["L"]))
    require(sorted(actual) == expected, f"Alpine source mismatch: {set(actual) ^ set(expected)}")


def check_inputs(root):
    check_alpine(root)
    for path in (root / "build").rglob("*"):
        if path.is_file():
            require(path.read_bytes() == path.relative_to(root / "build").read_bytes(),
                    f"Build recipe changed: {path.name}")
    info = subprocess.check_output(["go", "version", "-m", "dist/inferbraid-v1.0.0-linux-amd64"],
                                   text=True)
    linked = json.loads((root / "go/linked.json").read_bytes())
    require([s.split()[1:] for s in info.splitlines() if s.startswith("\tdep")] ==
            [[x["module"], x["version"], x["goSum"]] for x in linked], "Go module mismatch")
    lock = Path("dashboard/package-lock.json")
    require(sha(lock) == "a0ad291b041baf3d9dc0b22103d844fd78b80b7a5e5d2f90990ab09a311e18a7",
            "Dashboard lockfile changed")
    packages = json.loads(lock.read_bytes())["packages"]
    for item in json.loads((root / "dashboard/distributed.json").read_bytes()):
        package = packages["node_modules/" + item["name"]]
        require(all(package[k] == item[k] for k in ("version", "integrity")), "Dashboard mismatch")


def build(source):
    require(os.environ["GITHUB_REF_NAME"] == NEW and sha(source) == SOURCE, "Unexpected source")
    name = "inferbraid-v1.0.0-third-party-source"
    with tempfile.TemporaryDirectory() as tmp:
        with tarfile.open(source) as archive:
            require(all(m.isfile() for m in archive), "Unexpected source member")
            archive.extractall(tmp, filter="data")
        root = Path(tmp) / f"inferbraid-{OLD}-third-party-source"
        check_inputs(root)
        stdlib = subprocess.check_output(
            ["go", "list", "-deps", "-f", "{{if .Standard}}{{.ImportPath}}{{end}}", "./cmd/inferbraid"],
            env=dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0"))
        (root / "go/stdlib.txt").write_bytes(stdlib)
        guide = root / "BUILDING.md"
        guide.write_text(guide.read_text().replace(OLD, NEW).replace(
            "8b5ae0bc6956920aaa817ce492ed885b1732fe6d", os.environ["GITHUB_SHA"]).replace(
            "Run scripts/prepare-prerelease.sh once in a clean output directory for the SBOMs and package checksums.",
            "See .github/workflows/release.yml for the final packaging steps."))
        notices = root / "THIRD-PARTY-NOTICES.txt"
        notices.write_text(notices.read_text().replace(OLD, NEW))
        (DIST / notices.name).write_bytes(notices.read_bytes())
        (DIST / "LICENSE").write_bytes(Path("LICENSE").read_bytes())
        files = sorted(p for p in root.rglob("*") if p.is_file())
        sums = root / "FILES.sha256"
        sums.write_text("".join(f"{sha(p)}  {p.relative_to(root)}\n" for p in files if p != sums))
        with tarfile.open(DIST / (name + ".tar.gz"), "w:gz") as archive:
            for path in files:
                member = tarfile.TarInfo(str(Path(name) / path.relative_to(root)))
                member.size = path.stat().st_size
                member.mode = 0o755 if os.access(path, os.X_OK) else 0o644
                with path.open("rb") as stream:
                    archive.addfile(member, stream)


if __name__ == "__main__":
    build(Path(sys.argv[1]))
