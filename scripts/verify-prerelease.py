"""Offline verification of a frozen Linux amd64 Core prerelease directory."""
import argparse
import base64
from datetime import datetime, timezone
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


PRINCIPAL = r"[A-Za-z0-9][A-Za-z0-9._@+-]*"
PUBLIC_KEY = r"ssh-ed25519 ([A-Za-z0-9+/]{68})(?: [!-~][ -~]*)?"
GRANT = (rf"({PRINCIPAL}) " + r'valid-after="([0-9]{14}Z)",valid-before="([0-9]{14}Z)" '
         + PUBLIC_KEY)


def strict_json(raw):
    def unique(pairs):
        result = dict(pairs)
        require(len(result) == len(pairs), "duplicate JSON field")
        return result

    def invalid(value):
        raise ValueError("non-finite JSON number")

    return json.loads(raw.decode("utf-8"), object_pairs_hook=unique, parse_constant=invalid)


def lines(path):
    raw = path.read_bytes().decode("ascii")
    if not raw:
        return []
    require(raw.endswith("\n") and "\r" not in raw, "expected LF-terminated records")
    return raw[:-1].split("\n")


def check_policy(policy, publisher):
    def key(encoded):
        blob = base64.b64decode(encoded, validate=True)
        require(blob.startswith(b"\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20"),
                "invalid Ed25519 key")
        return encoded

    def stamp(value):
        return datetime.strptime(value, "%Y%m%d%H%M%SZ").replace(tzinfo=timezone.utc)

    require(re.fullmatch(PRINCIPAL, publisher), "invalid publisher")
    revoked = set()
    for line in lines(policy / "revoked"):
        match = re.fullmatch(PUBLIC_KEY, line)
        require(match, "invalid revocation")
        revoked.add(key(match[1]))
    active = set()
    now = datetime.now(timezone.utc)
    for line in lines(policy / "allowed_signers"):
        match = re.fullmatch(GRANT, line)
        require(match and match[1] == publisher, "invalid signer grant")
        start, end = stamp(match[2]), stamp(match[3])
        require(start < end, "invalid signer window")
        public = key(match[4])
        if start <= now < end:
            active.add(public)
    require(active - revoked, "no active approved signer")


def verify(directory, policy, version, commit):
    require(len(version) <= 128 and re.fullmatch(
        r"v[0-9]+\.[0-9]+\.[0-9]+-[A-Za-z0-9][A-Za-z0-9-]*(?:\.[A-Za-z0-9-]+)*", version)
            and re.fullmatch("[0-9a-f]{40}", commit), "invalid release identity")
    for name in ("allowed_signers", "revoked", "origin.json"):
        path = policy / name
        require(not path.resolve().is_relative_to(directory.resolve())
                and path.is_file() and not path.is_symlink(), "external policy required")
    origin = (policy / "origin.json").read_bytes()
    data = strict_json(origin)
    require(isinstance(data, dict) and set(data) == {"publisher", "issuer", "rootVersion", "builder", "source", "review",
                          "version", "commit", "manifest", "validAfter", "validBefore"},
            "unexpected origin fields")
    for field in ("publisher", "issuer", "rootVersion", "builder", "source", "review"):
        require(isinstance(data[field], str) and data[field].isprintable()
                and data[field] == data[field].strip(), f"invalid {field}")
    check_policy(policy, data["publisher"])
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
        records = lines(directory / (name + ".buildinfo"))
        values = dict(line.split("=", 1) for line in records)
        require(len(values) == len(records), "duplicate build field")
        return values

    require(fields(binary) == dict(version=version, commit=commit, platform="linux/amd64",
                                   go="go1.26.12", node="v22.22.0", npm="10.9.4"),
            "binary build mismatch")
    info = fields(image)
    require(set(info) == {"version", "binary", "image", "imageId"}
            and info["version"] == version and info["binary"] == binary
            and re.fullmatch(r"[a-z0-9][a-z0-9._:/-]*:" + re.escape(version), info["image"])
            and re.fullmatch("sha256:[a-f0-9]{64}", info["imageId"])
            and re.fullmatch(rb"sha256:[a-f0-9]{64}\n", (directory / (image + ".archive.digest")).read_bytes()),
            "image build mismatch")
    for scope in ("image", "dashboard"):
        bom = strict_json((directory / (scope + ".cdx.json")).read_bytes())
        require(bom["bomFormat"] == "CycloneDX" and re.fullmatch(r"1\.[0-9]+", bom["specVersion"])
                and isinstance(bom["components"], list) and bom["components"]
                and all(isinstance(c.get("name"), str) and c["name"].strip()
                        for c in bom["components"]), f"invalid {scope} inventory")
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
