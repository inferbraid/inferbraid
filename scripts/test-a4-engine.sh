#!/usr/bin/env bash
# Build the A2 standalone scorer outside the checkout and run only the A4 fixture.
set -euo pipefail
mode=receipts
if [[ $# == 2 && $1 == --plain && $2 == /* && ! -e $2 ]]; then
  mode=plain
  output=$2
elif [[ $# != 0 ]]; then
  echo 'Usage: bash scripts/test-a4-engine.sh [--plain /absolute/new-directory]' >&2
  exit 2
fi
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GOOS=linux GOARCH="$(go env GOHOSTARCH)" CGO_ENABLED=0
bash scripts/plugin-tool.sh init stream-score "$work/score"
if [[ $mode == receipts ]]; then
# Add a test-only receipt at the successful RPC return, leaving scores unchanged.
sed '/return out, nil/i\
    if err := receipt(req); err != nil { return nil, err }
' "$work/score/main.go" > "$work/main.go"
mv "$work/main.go" "$work/score/main.go"
cat >> "$work/score/main.go" <<'GO'

func receipt(req *pluginv1.L2DecisionRequest) error {
    c := req.GetCandidates()
    if len(c) != 2 || c[0].Id != "a" || c[1].Id != "b" ||
        c[0].Generation != "1" || c[1].Generation != "1" ||
        len(c[0].Attrs)+len(c[1].Attrs)+len(req.AggregatedScores) != 0 {
        return fmt.Errorf("unexpected Score candidates")
    }
    f, err := os.OpenFile(os.Getenv("IB_A4_RECEIPTS"), os.O_APPEND|os.O_WRONLY, 0)
    if err != nil { return err }
    defer f.Close()
    _, err = fmt.Fprintln(f, req.GetCall().GetRequestId())
    return err
}
GO
fi
(cd "$work/score" && GOWORK=off go build -trimpath -mod=readonly -o "$work/scorer" .)
go test -c -o "$work/full" ./tests/e2e/full
docker run --rm --network none -e IB_A4_ENGINE=1 -e IB_A4_MODE="$mode" \
  -v "$work/scorer:/score1:ro" -v "$work/full:/full:ro" \
  --entrypoint /full redis:8.4-alpine \
  -test.run '^TestEngineScoreComparison$' -test.v -test.timeout 60s | tee "$work/result"
grep -Fq -- '--- PASS: TestEngineScoreComparison (' "$work/result" || {
  echo 'Missing Linux engine comparison evidence' >&2
  exit 1
}
grep -Fq "completed engine comparison mode=$mode" "$work/result" || {
  echo "Missing evidence for $mode mode" >&2
  exit 1
}
if [[ $mode == plain ]]; then
  mkdir -m 700 "$output"
  cp "$work/scorer" "$output/stream-score"
  cmp "$work/scorer" "$output/stream-score"
  echo "Standalone stream-score linux/$GOARCH SHA256"
  if command -v sha256sum >/dev/null; then
    sha256sum "$output/stream-score"
  else
    shasum -a 256 "$output/stream-score"
  fi
fi
