"""Exercise real SSH signatures using only throwaway test identities."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[1] / "verify-prerelease.py"
VERSION = "v0.1.0-alpha.2"
COMMIT = "a" * 40


class Verification(unittest.TestCase):
    def test_policy_and_bundle(self):
        with tempfile.TemporaryDirectory(dir=SCRIPT.parents[1]) as tmp:
            root = Path(tmp)
            bundle = root / "bundle"
            bundle.mkdir()
            env = dict(os.environ, HOME=tmp, SSH_AUTH_SOCK="")

            def ssh(*args):
                subprocess.run(["ssh-keygen", "-q", *args], cwd=root, env=env, check=True)

            for key in ("old", "new"):
                ssh("-t", "ed25519", "-N", "", "-f", key, "-C", "test-only")
            old, new = [(root / (k + ".pub")).read_text() for k in ("old", "new")]
            allowed = root / "allowed_signers"
            grant = 'test valid-after="20200101000000Z",valid-before="20990101000000Z" '
            allowed.write_text(grant + old)
            revoked = root / "revoked"
            revoked.touch()
            binary = f"inferbraid-{VERSION}-linux-amd64"
            archive = f"inferbraid-core-image-{VERSION}.tar.gz"
            image = f"core-image-{VERSION}"
            assets = {}
            for name in (binary, archive):
                assets[name] = b"fixture"
                assets[name + ".sha256"] = f"{hashlib.sha256(b'fixture').hexdigest()}  {name}\n".encode()
            assets[binary + ".buildinfo"] = (
                f"version={VERSION}\ngo=go1.26.12\nplatform=linux/amd64\ncommit={COMMIT}\n"
                "node=v22.22.0\nnpm=10.9.4\n").encode()
            assets[image + ".buildinfo"] = (
                f"version={VERSION}\nimage=fixture:{VERSION}\nimageId=sha256:{'0'*64}\nbinary={binary}\n").encode()
            assets[image + ".archive.digest"] = f"sha256:{'1'*64}\n".encode()
            for scope in ("dashboard", "image"):
                assets[scope + ".cdx.json"] = json.dumps(dict(
                    bomFormat="CycloneDX", specVersion="1.6", components=[dict(name=scope)])).encode()

            def sign(key, prefix=b"", **changes):
                sums = bundle / "SHA256SUMS"
                lines = []
                for name, content in sorted((assets | changes).items()):
                    (bundle / name).write_bytes(content)
                    lines.append(f"{hashlib.sha256(content).hexdigest()}  ./{name}\n")
                sums.write_text("".join(lines))
                (bundle / "SHA256SUMS.sig").unlink(missing_ok=True)
                origin = json.dumps(dict(
                    version=VERSION, commit=COMMIT, publisher="test", issuer="fixture",
                    rootVersion="1", builder="local", source="example.invalid", review="0" * 64,
                    validAfter=0, validBefore=4102444800,
                    manifest=hashlib.sha256(sums.read_bytes()).hexdigest())).encode()
                origin = b"{" + prefix + origin[1:]
                (root / "origin.json").write_bytes(origin)
                namespace = "inferbraid-prerelease-" + hashlib.sha256(origin).hexdigest()
                ssh("-Y", "sign", "-n", namespace, "-f", key, str(sums))

            def check(success):
                result = subprocess.run([sys.executable, SCRIPT, bundle, root, VERSION, COMMIT],
                                        env=env, capture_output=True)
                self.assertEqual(result.returncode == 0, success, result.stderr)

            sign("old")
            check(True)
            for bad in ("test ", grant.replace("test ", "* "), grant.replace("test ", "test,other "),
                        grant.replace("20990101000000", "20210101000000")):
                with self.subTest(grant=bad):
                    allowed.write_text(bad + old)
                    check(False)
            allowed.write_text(grant + old)
            sign("old", b'"publisher":"other",')
            check(False)
            sign("old", **{"dashboard.cdx.json": b'{"components":[],' + assets["dashboard.cdx.json"][1:]})
            check(False)
            sign("old", **{image + ".buildinfo": b"version=other\n" + assets[image + ".buildinfo"]})
            check(False)
            sign("old")
            (bundle / binary).write_bytes(b"modified")
            check(False)
            (bundle / archive).unlink()
            check(False)
            sign("old", **{"image.cdx.json": b"{}"})
            check(False)
            sign("old", **{binary + ".buildinfo": assets[binary + ".buildinfo"].replace(
                COMMIT.encode(), b"b" * 40)})
            check(False)
            sign("new")
            check(False)
            allowed.write_text(grant + old + grant + new)
            check(True)
            origin = (root / "origin.json").read_bytes()
            (root / "origin.json").write_bytes(origin.replace(b"local", b"other"))
            check(False)
            (root / "origin.json").write_bytes(origin)
            revoked.write_text(old)
            check(True)
            sign("old")
            check(False)
            allowed.write_text(grant + new)
            sign("new")
            check(True)


if __name__ == "__main__":
    unittest.main()
