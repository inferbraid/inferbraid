# Deploy InferBraid

English | [简体中文](quickstart.zh-CN.md)

Run Core on one Linux host in `merged` mode with SQLite. The inference listener uses `8080`; the embedded Dashboard and Admin REST API use `9090`. Choose the binary or Docker. Configuration and request examples are the same for both.

You need Bash, curl, OpenSSL, and standard Linux utilities. The container option also needs Docker. Run the following in the same shell to create a private state directory and an Admin token:

```bash
state="${XDG_STATE_HOME:-$HOME/.local/state}/inferbraid"
install -d -m 0700 "$state" "$state/data"
if [ ! -e "$state/admin.token" ]; then
  (umask 077; openssl rand -hex 32 > "$state/admin.token")
fi
```

## Option A: Binary

Select an actual tag from [GitHub Releases](https://github.com/inferbraid/inferbraid/releases). The release workflow packages a `linux-amd64` binary and a SHA-256 checksum:

```bash
VERSION=vX.Y.Z                  # Replace with a published tag
asset="inferbraid-${VERSION}-linux-amd64"
base="https://github.com/inferbraid/inferbraid/releases/download/${VERSION}"
(
  cd "$state" || exit 1
  curl -fLO "$base/$asset" &&
    curl -fLO "$base/$asset.sha256" &&
    sha256sum -c "$asset.sha256" &&
    install -m 0755 "$asset" inferbraid
)
"$state/inferbraid" version
```

If there is no release asset for your host, build from the repository root with the Go toolchain from `go.mod`, Node.js 22, npm, and Make:

```bash
(cd dashboard && npm ci && npm run build) &&
  make build &&
  install -m 0755 bin/inferbraid "$state/inferbraid"
```

Start Core in the foreground. Use a second terminal to make requests:

```bash
"$state/inferbraid" serve \
  --mode merged \
  --production \
  --admin-token-file "$state/admin.token" \
  --store "sqlite://$state/data/inferbraid.db" \
  --listen 127.0.0.1:8080 \
  --admin-listen 127.0.0.1:9090
```

## Option B: Docker

For **v1.0.0** GHCR requires authorization. Without it, download all eleven
release attachments to a clean directory, independently check the hash of
`SHA256SUMS`, then run `sha256sum -c SHA256SUMS && docker load -i core.tar`
in a clean Docker environment. Set `IMAGE=ghcr.io/inferbraid/inferbraid/core:v1.0.0`
and skip the pull and build commands below. This version is unsigned.

Use the Core image for the same tag from [Releases](https://github.com/inferbraid/inferbraid/releases). To pin the image, replace `:<tag>` with `@<digest>` from the release's `core-image-<tag>.digest` asset.

```bash
VERSION=vX.Y.Z                  # Replace with a published tag
IMAGE="ghcr.io/inferbraid/inferbraid/core:$VERSION"
docker pull "$IMAGE"
```

If a published image is unavailable, build one from the repository root. This example uses Linux AMD64, the same platform as the release workflow:

```bash
(cd dashboard && npm ci && npm run build) &&
  make artifacts-core VERSION=dev &&
  IMAGE_REPOSITORY=inferbraid/core SAVE_IMAGE=0 make artifacts-image VERSION=dev
IMAGE=inferbraid/core:dev
```

The image runs as UID/GID `10001:10001`. Prepare a writable data directory and a read-only token mount for a standard Linux Docker daemon. Omit `sudo` if running as root. The container uses its own database, separate from option A.

```bash
install -d -m 0700 "$state/docker"
sudo install -d -o 10001 -g 10001 -m 0700 "$state/docker/data"
sudo install -o 10001 -g 10001 -m 0600 "$state/admin.token" "$state/docker/admin.token"

docker run --rm --name inferbraid \
  --publish 127.0.0.1:8080:8080 \
  --publish 127.0.0.1:9090:9090 \
  --mount "type=bind,src=$state/docker/data,dst=/var/lib/inferbraid" \
  --mount "type=bind,src=$state/docker/admin.token,dst=/run/secrets/inferbraid-admin,readonly" \
  "$IMAGE" serve \
  --mode merged \
  --production \
  --admin-token-file /run/secrets/inferbraid-admin \
  --store sqlite:///var/lib/inferbraid/inferbraid.db \
  --listen :8080 \
  --admin-listen :9090
```

In the container, `127.0.0.1` refers to that container. Use an upstream reachable from the gateway and allowed by its target checks. The default configuration rejects private, loopback, and link-local addresses; using a container service name does not override the check. The mounted directory survives container restarts. Back up the SQLite database and its `.wrapping-key` sidecar, or preserve the explicit wrapping key if you supply one.

## Publish your first model

1. Open the [Dashboard](http://127.0.0.1:9090/) and sign in with the contents of `admin.token`. Use `default` for both the namespace and release group.
2. If the upstream needs a token, create an **Upstream credential** with the full Authorization value, for example `Bearer <upstream-token>`. Create a **Backend pool** of type **External API**. Supply one reachable HTTPS base URL (such as `https://models.example.test`, without the full `/v1/chat/completions` path), the upstream model name, and the credential if required.
3. Create an **Entry** with Host `chat.example.test`, path prefix `/`, and matching by the model name in the request. Use the public access mode with API key authentication and select **Use namespace Caller API keys**. Create a **Model route** for the public model name `my-chat`, targeting the pool from the previous step. The operation is `openai.chat`.
4. Create a key in **Caller API keys**, allow it to use the entry and `my-chat`, and save the displayed token. The caller key is separate from the Admin token and the upstream credential.
5. In the publish view, select `default`, then **Preview** and **Publish**. Wait for the release to converge and the data plane to admit traffic. Saving drafts does not change routing.

```bash
curl -fsS http://127.0.0.1:9090/readyz
curl -fsS http://127.0.0.1:8080/readyz

read -r -s -p 'Caller API key: ' CALLER_KEY
printf '\n'
curl -fsS http://127.0.0.1:8080/v1/chat/completions \
  -H 'Host: chat.example.test' \
  -H "Authorization: Bearer $CALLER_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"my-chat","messages":[{"role":"user","content":"Hello"}]}'
unset CALLER_KEY
```

For SSE, use the same headers, add `"stream": true` to the JSON body, and pass `-N` to curl. If you have no upstream model, the [standalone example](../examples/standalone/) starts a mock and automates configuration, release, and inference. For automation against an existing gateway, use the [Admin REST API](../api/admin/v1/openapi.yaml) or `inferbraid apply`, `preview`, `publish`, and `status`. Run each subcommand with `-h` for flags.

## `serve` flags

| Flag | Purpose |
| --- | --- |
| `--mode merged\|cp\|dp` | Default `merged`; use `cp` for configuration and releases, `dp` for inference in a split deployment. |
| `--listen` / `--admin-listen` | Inference / Admin and Dashboard addresses. Merged defaults: `:8080` / `127.0.0.1:9090`. Split CP defaults to `:9090` with mTLS. |
| `--release-group` | Runtime group targeted by a release. Default: `default`. |
| `--store` | Configuration Store DSN. The quickstart uses an absolute SQLite path, such as `sqlite:///var/lib/inferbraid/inferbraid.db`. The CLI defaults to `sqlite:///tmp/inferbraid.db`. DP does not use this flag. |
| `--production` | Enables strict security defaults. Rejects empty tokens and `test-token`; does not add TLS to the merged listeners. |
| `--admin-token-file` | Reads the Admin token from a file. Prefer this to the development-only `--admin-token` flag. |
| `--allow-insecure-admin` | Allow non-loopback Admin without production configuration in merged mode. Development only; incompatible with `--production`. |
| `--operator-token-file` | Optional dedicated CRD writer in merged or CP mode. First use reserves the empty `default` namespace and served group. See [ownership limits](features.md). |
| `--disable-dashboard` / `--dashboard-dir` | Disable the Dashboard, or override embedded assets with a directory containing `index.html`. |
| `--plugin-trust-file` / `--development-plugins` | Choose one with a catalog. The latter is restricted to isolated development. |
| `--plugin-catalog-file` | Local JSON catalog of installed external versions. See [plugin development](plugins.md). |
| `--metrics-addr` | Optional protected metrics listener. |
| `--connect-timeout` / `--first-content-timeout` | Upstream connection / first useful response content timeout. Defaults: `5s` / `30s`. |
| `--stream-idle-timeout` / `--request-timeout` | Stream idle / whole request timeout. Both default to `30s`; review both for long streams. |
| `--max-concurrent` | Local admitted concurrency limit. `0` disables the limit. |
| `--service-id`, `--tls-cert`, `--tls-key`, `--tls-ca` | Instance identity and mTLS material for split CP/DP startup. |
| `--control-listen` / `--control-url` | CP sync listen address (default `:9091`) / comma-separated CP mTLS URLs as seen by DP. A session uses one CP at a time. |
| `--wrapping-key-file` | Key used to protect upstream credentials. Required for a standalone CP. With a normal file-backed SQLite path in merged mode, Core uses a sidecar when no file is supplied. |

Run `inferbraid serve -h` for the full list. `--upstream` is a merged development-only proxy demo; it does not exercise plan publication or plugins. Use `--allow-loopback` only for local mock backends. Non-loopback Admin in merged mode requires `--production --admin-token-file` unless the development bypass is explicitly enabled. For remote deployments, restrict Admin and control sync to the management network and terminate client-facing TLS at a trusted ingress. The single-node examples do not describe an HA topology. See [production acceptance](features.md#production-acceptance) and the [split deployment notes](../deploy/core/README.md).

## Troubleshooting

- **Dashboard does not load:** Use the Admin port (`9090` here). Check that `--disable-dashboard` is absent and that the source build included the Dashboard bundle.
- **Inference `/healthz` passes but `/readyz` returns `503`:** The process is live. Publish a plan for its release group and wait for application and admission.
- **Route or auth error:** Check the request Host, model alias, entry, and release group. Use a caller key for inference, not the Admin token.
- **Upstream error:** From the gateway's network, verify the HTTPS base URL, upstream model, credential, and timeouts. In Docker, use the address as seen by the container.
