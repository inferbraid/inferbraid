"""Offline verification of a frozen Linux amd64 Core prerelease directory."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys
import time


def require(ok, message):
    if not ok:
        raise ValueError(message)


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def verify(directory, policy, version, commit):
    require(re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+-[A-Za-z0-9][A-Za-z0-9.-]*", version)
            and re.fullmatch("[0-9a-f]{40}", commit), "invalid release identity")
    for name in ("allowed_signers", "revoked", "origin.json"):
        path = policy / name
        require(not path.resolve().is_relative_to(directory.resolve())
                and path.is_file() and not path.is_symlink(), "external policy required")
    origin = (policy / "origin.json").read_bytes()
    data = json.loads(origin)
    for field in ("publisher", "issuer", "rootVersion", "builder", "source", "review"):
        require(isinstance(data[field], str) and data[field].strip(), f"missing {field}")
    require(data["commit"] == commit and data["version"] == version, "origin mismatch")
    require(type(data["validAfter"]) is int and type(data["validBefore"]) is int
            and data["validAfter"] <= time.time() < data["validBefore"], "outside approval window")
    require(re.fullmatch("[0-9a-f]{64}", data["review"]), "invalid review digest")
    namespace = "inferbraid-prerelease-" + hashlib.sha256(origin).hexdigest()

    binary = f"inferbraid-{version}-linux-amd64"
    archive = f"inferbraid-core-image-{version}.tar.gz"
    image = f"core-image-{version}"
    names = {binary, binary + ".buildinfo", archive, image + ".buildinfo",
             image + ".archive.digest", "dashboard.cdx.json", "image.cdx.json",
             binary + ".sha256", archive + ".sha256"}
    entries = list(directory.iterdir())
    require({p.name for p in entries} == names | {"SHA256SUMS", "SHA256SUMS.sig"}
            and all(not p.is_symlink() and p.is_file() and p.stat().st_size for p in entries),
            "unexpected, missing or unsafe asset")
    sums = (directory / "SHA256SUMS").read_bytes()
    require(hashlib.sha256(sums).hexdigest() == data["manifest"], "unapproved manifest")
    subprocess.run(["ssh-keygen", "-Y", "verify", "-f", str(policy / "allowed_signers"),
                    "-r", str(policy / "revoked"), "-I", data["publisher"], "-n", namespace,
                    "-s", str(directory / "SHA256SUMS.sig")], input=sums, check=True)

    hashes = {name: digest(directory / name) for name in names}
    expected = "".join(f"{hashes[name]}  ./{name}\n" for name in sorted(names))
    require(sums == expected.encode(), "manifest mismatch")
    for name in (binary, archive):
        require((directory / (name + ".sha256")).read_bytes()
                == f"{hashes[name]}  {name}\n".encode(), "sidecar mismatch")

    def fields(name):
        lines = (directory / (name + ".buildinfo")).read_text().splitlines()
        values = dict(line.split("=", 1) for line in lines)
        require(len(values) == len(lines), "duplicate build field")
        return values

    require(fields(binary) == dict(version=version, commit=commit, platform="linux/amd64",
                                   go="go1.26.0", node="v22.22.0", npm="10.9.4"),
            "binary build mismatch")
    info = fields(image)
    require(info["version"] == version and info["binary"] == binary and info["image"]
            and re.fullmatch("sha256:[a-f0-9]{64}", info["imageId"])
            and re.fullmatch("sha256:[a-f0-9]{64}\n", (directory / (image + ".archive.digest")).read_text()),
            "image build mismatch")
    for scope in ("image", "dashboard"):
        bom = json.loads((directory / (scope + ".cdx.json")).read_bytes())
        require(bom["bomFormat"] == "CycloneDX" and bom["specVersion"]
                and isinstance(bom["components"], list) and bom["components"]
                and all(c.get("name") for c in bom["components"]), f"invalid {scope} inventory")
    print("Verified", version, commit, namespace, hashlib.sha256(sums).hexdigest())


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("policy", type=Path)
    parser.add_argument("version")
    parser.add_argument("commit")
    try:
        verify(**vars(parser.parse_args()))
    except (OSError, ValueError, KeyError, TypeError, AttributeError, subprocess.CalledProcessError) as exc:
        sys.exit(f"STOP: {exc}")
