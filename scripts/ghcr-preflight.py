"""Read-only Core registry diagnostics. Never log credentials or server text."""
import base64
import http.client
import json
import os
import re
import sys

NAME = "inferbraid/inferbraid/core"
PREFIX = "/v2/" + NAME
TOKEN = "/token?service=ghcr.io&scope=repository:" + NAME + ":pull"


def get(path, authorization):
    headers = {"Accept": "application/vnd.oci.image.manifest.v1+json, "
                         "application/vnd.docker.distribution.manifest.v2+json, "
                         "application/vnd.oci.image.index.v1+json, "
                         "application/vnd.docker.distribution.manifest.list.v2+json, application/json"}
    if authorization:
        headers["Authorization"] = authorization
    conn = http.client.HTTPSConnection("ghcr.io", timeout=20)
    try:
        conn.request("GET", path, headers=headers)
        response = conn.getresponse()
        body = response.read(1024 * 1024 + 1)
        if len(body) > 1024 * 1024:
            raise ValueError("Oversized response")
        return response.status, body
    finally:
        conn.close()


def probe(label, version, credentials):
    stage = "token"
    try:
        status, body = get(TOKEN, credentials)
        print(f"{label} token HTTP {status}")
        if status == 401 and credentials is None and version == "v1.0.0":
            print("v1.0.0 restricted registry: use the public offline archive")
            return True
        if status != 200:
            return False
        token = json.loads(body)["token"]
        if not isinstance(token, str) or not re.fullmatch(r"[A-Za-z0-9._~+/-]+=*", token):
            return False
        auth = "Bearer " + token
        stage = "package"
        status, body = get(PREFIX + "/tags/list?n=1", auth)
        print(f"{label} package listing HTTP {status}")
        if status != 200:
            return False
        listing = json.loads(body)
        tags = listing["tags"]
        if listing["name"] != NAME or not isinstance(tags, list) or not all(
                isinstance(tag, str) and tag for tag in tags):
            return False
        print(f"{label} package readable")
        stage = "manifest"
        status, body = get(PREFIX + "/manifests/" + version, auth)
        print(f"{label} manifest HTTP {status}")
        if status == 200 or version in tags:
            print(f"{label} version conflict")
            return False
        if status == 404 and [e["code"] for e in json.loads(body)["errors"]] == ["MANIFEST_UNKNOWN"]:
            print(f"{label} version absent")
            return True
    except Exception:
        # Exceptions can contain raw headers, response bodies or protocol lines.
        print(f"{label} {stage} check inconclusive")
    return False


def main(env):
    owner = env.get("RELEASE_OWNER_ID", "")
    actor = env.get("GITHUB_ACTOR", "")
    version = env.get("VERSION", "")
    if not (env.get("GITHUB_EVENT_NAME") == "workflow_dispatch"
            and env.get("GITHUB_REPOSITORY") == "inferbraid/inferbraid"
            and env.get("GITHUB_REF") == "refs/heads/main"
            and env.get("GITHUB_RUN_ATTEMPT") == "1"
            and re.fullmatch("[1-9][0-9]*", owner) and env.get("GITHUB_ACTOR_ID") == owner
            and actor and env.get("GITHUB_TRIGGERING_ACTOR") == actor and env.get("GH_TOKEN")
            and len(version) <= 128 and re.fullmatch(r"v(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}", version)):
        print("Unauthorized context or invalid final version")
        return 1
    print(f"ghcr.io/{NAME}:{version} (read only, push permission untested)")
    basic = base64.b64encode((actor + ":" + env["GH_TOKEN"]).encode()).decode()
    authenticated = probe("Actions", version, "Basic " + basic)
    anonymous = probe("Anonymous", version, None)
    if not (authenticated and anonymous):
        print("Stop. A failed read cannot prove the package is missing.")
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(os.environ))
