#!/usr/bin/env bash
# Developer helper for third-party InferBraid plugins. It operates on
# independent Go modules that depend only on the public API module.
# Proposed commands from the iteration plan; scripts first, CLI later.
set -euo pipefail
export GOWORK=off

verify_api() {
  local files=(api/plugin/v1/plugin.pb.go api/plugin/v1/plugin_grpc.pb.go)
  local hash=(sha256sum)
  if ! command -v sha256sum >/dev/null; then hash=(shasum -a 256); fi
  # Check the exact file set as well as both hashes. Never take paths from
  # the manifest or accept a truncated list with just one valid entry.
  local file
  for file in api.sha256 "${files[@]}"; do
    if [[ ! -f "$file" || -L "$file" ]]; then
      echo "Expected a regular file: $file" >&2
      return 1
    fi
  done
  if ! "${hash[@]}" "${files[@]}" | cmp -s - api.sha256; then
    echo "Public plugin bindings do not match api.sha256" >&2
    return 1
  fi
}

usage() {
  cat <<'EOF'
Usage: scripts/plugin-tool.sh <command> [args]

Commands:
  init <name> [dir]   scaffold a minimal gRPC plugin module (stages: Score)
  validate [dir]      build + go vet (non-zero on failure)
  test [dir]          run the module's contract tests (non-zero on failure)
  inspect [dir]       show module, pinned public API and declared stages
  list                list bundled example plugins

The script never modifies the Core module. Plugins use their own go.mod with
a verified snapshot of the public plugin bindings. Run untrusted modules only in isolation.
EOF
}

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CMD="${1:-}"
shift || true

case "${CMD}" in
  init)
    NAME="${1:-}"
    DIR="${2:-./${NAME}}"
    if [[ -z "${NAME}" || ! "${NAME}" =~ ^[a-z0-9][a-z0-9-]*$ ]]; then
      echo "init: name must be lowercase kebab-case" >&2; exit 2
    fi
    while [[ "$DIR" != / && "$DIR" == */ ]]; do DIR="${DIR%/}"; done
    if [[ -L "$DIR" || ( -e "$DIR" && ! -d "$DIR" ) ]]; then
      echo "init: expected a real directory" >&2; exit 2
    fi
    mkdir -p -- "$DIR"
    (
      cd -- "$DIR"
      shopt -s nullglob dotglob
      entries=(*)
      if (( ${#entries[@]} )); then
        echo "init: directory must be empty" >&2; exit 2
      fi
      set -C
      template="$ROOT/scripts/plugin-template"
      module="github.com/inferbraid/inferbraid-examples/$NAME"
      mkdir -p api/plugin/v1
      cp "$ROOT"/api/plugin/v1/{plugin,plugin_grpc}.pb.go api/plugin/v1/
      cp "$ROOT/LICENSE" api/plugin/v1/
      cp "$template/api.sha256" .
      verify_api
      for file in go.mod main.go contract_test.go; do
        sed -e "s|MODULEPATH|$module|g" -e "s/NAMEHERE/$NAME/g" "$template/$file.tmpl" > "$file"
      done
      cp "$template/go.sum.tmpl" go.sum
    )
    printf 'Scaffolded %s (run: scripts/plugin-tool.sh test %q)\n' "$DIR" "$DIR"
    ;;
  validate|test)
    DIR="${1:-.}"
    if [[ ! -f "${DIR}/go.mod" ]]; then
      echo "${CMD}: ${DIR} is not a Go module (missing go.mod)" >&2; exit 2
    fi
    (
      cd -- "${DIR}"
      echo "== build =="
      if [[ -e api.sha256 || -L api.sha256 || -f api/plugin/v1/LICENSE ]]; then
        verify_api
      fi
      go build -mod=readonly ./...
      echo "== vet =="
      go vet ./...
      if [[ "${CMD}" == "test" ]]; then
        echo "== test =="
        go test -count=1 ./...
      fi
    )
    ;;
  inspect)
    DIR="${1:-.}"
    if [[ ! -f "${DIR}/go.mod" ]]; then
      echo "inspect: ${DIR} is not a Go module" >&2; exit 2
    fi
    echo "module: $(grep '^module ' "${DIR}/go.mod" | awk '{print $2}')"
    if [[ -f "$DIR/api.sha256" ]]; then
      cat "$DIR/api.sha256"
    else
      echo "public API pin: $(grep 'github.com/inferbraid/inferbraid v' "${DIR}/go.mod" | awk '{print $2}')"
    fi
    echo "declared stages:"
    grep -rhoE '"(RequestAdmit|Match|Filter|Select|Score|Pick|ConsumeEvents)"' "${DIR}" --include='*.go' | sort -u || true
    echo "installed: check Admin API GET /admin/v1/plugins for declared versions"
    echo "mounted: check the applied plan stages for mountId/stage"
    echo "effective: check Admin API GET /admin/v1/status for committedRevision/admitted"
    ;;
  list)
    echo "bundled example plugins:"
    find "${ROOT}/examples/plugins" -mindepth 1 -maxdepth 1 -type d | sort | while read -r d; do
      printf '  %-24s %s\n' "$(basename "$d")" "$(test -f "${d}/go.mod" && echo 'independent module' || echo 'in-repo example')"
    done
    ;;
  help|"")
    usage
    ;;
  *)
    echo "unknown command: ${CMD}" >&2; usage; exit 2
    ;;
esac
