"""Compare a GitHub REST release snapshot with a previously approved directory.

Read-only. A match means no operation. Never treat an error as permission to create.
"""
import hashlib
import json
from pathlib import Path
import re
import sys


def check(version, directory, release):
    if (not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+-[A-Za-z0-9][A-Za-z0-9.-]*", version)
            or release["tag_name"] != version or release["draft"] is not False
            or release["prerelease"] is not True):
        raise ValueError("release channel or tag conflict")
    assets = release["assets"]
    remote = {a["name"]: a["digest"] for a in assets if a["state"] == "uploaded"}
    local = {}
    for path in directory.iterdir():
        if path.is_symlink() or not path.is_file():
            raise ValueError("unexpected local entry")
        with path.open("rb") as stream:
            local[path.name] = "sha256:" + hashlib.file_digest(stream, "sha256").hexdigest()
    if "SHA256SUMS" not in local or len(remote) != len(assets) or remote != local:
        raise ValueError("release asset conflict")


if __name__ == "__main__":
    try:
        check(sys.argv[1], Path(sys.argv[2]), json.load(sys.stdin))
    except (IndexError, KeyError, TypeError, OSError, ValueError) as error:
        sys.exit(f"STOP: {error}")
    print("Identical prerelease assets. No action.")
