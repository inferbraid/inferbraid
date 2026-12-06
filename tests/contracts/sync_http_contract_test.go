package contracts_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

const syncHTTPContract = "../../api/sync/v1/http-exchange.schema.json#/$defs/"

func TestSyncHTTPControlMessageGolden(t *testing.T) {
	t.Parallel()
	schema := loadJSONSchema(t, syncHTTPContract+"controlMessage")
	var vector struct {
		Control       []json.RawMessage `json:"control"`
		AlternateNack json.RawMessage   `json:"alternateNack"`
		Streams       []struct {
			Snapshot json.RawMessage `json:"snapshot"`
			Delta    json.RawMessage `json:"delta"`
			Resync   json.RawMessage `json:"resync"`
		} `json:"streams"`
	}
	readJSON(t, "testdata/static-chat/sync.json", &vector)
	vector.Control = append(vector.Control, vector.AlternateNack)
	for _, stream := range vector.Streams {
		vector.Control = append(vector.Control,
			wrapSyncBody("snapshot", stream.Snapshot),
			wrapSyncBody("delta", stream.Delta),
			wrapSyncBody("resync", stream.Resync),
		)
	}
	for _, raw := range vector.Control {
		want := jsonValue(t, string(raw))
		if err := schema.Validate(want); err != nil {
			t.Errorf("golden control message %s: %v", raw, err)
		}
		var message syncv1.ControlMessage
		if err := json.Unmarshal(raw, &message); err != nil {
			t.Errorf("decode golden control message %s: %v", raw, err)
			continue
		}
		if err := message.Validate(); err != nil {
			t.Errorf("invalid Go control message %s: %v", raw, err)
		}
		wire, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		got := jsonValue(t, string(wire))
		if err := schema.Validate(got); err != nil {
			t.Errorf("Go control message %s: %v", wire, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("Go wire message changed the golden fields: got %s, want %s", wire, raw)
		}
	}
}

func wrapSyncBody(name string, body json.RawMessage) json.RawMessage {
	return json.RawMessage(`{"` + name + `":` + string(body) + `}`)
}

func TestSyncHTTPControlMessageShape(t *testing.T) {
	t.Parallel()
	schema := loadJSONSchema(t, syncHTTPContract+"controlMessage")
	for _, tc := range []struct {
		name string
		wire string
	}{
		{"empty", `{}`},
		{"null body", `{"hello":null}`},
		{"multiple bodies", `{"hello":{"instanceId":"dp","appliedRevision":""},"nack":{"stage":"hello","reason":"not_valid"}}`},
		{"envelope sibling", `{"callerKeys":{}}`},
		{"hello missing identity", `{"hello":{"appliedRevision":""}}`},
		{"hello unknown field", `{"hello":{"instanceId":"dp","appliedRevision":"","planVersion":"plan/v1"}}`},
		{"hello wrong version type", `{"hello":{"instanceId":"dp","appliedRevision":"","planVersions":[1]}}`},
		{"hello cursor missing scope", `{"hello":{"instanceId":"dp","appliedRevision":"","streamCursors":[{"version":"1"}]}}`},
		{"hello implementation version wrong type", `{"hello":{"instanceId":"dp","appliedRevision":"","builtinVersions":[{"name":"routing","version":1}]}}`},
		{"ack missing selection", `{"helloAck":{"releaseGroup":"test","sessionGeneration":"session"}}`},
		{"prepare missing plan digest", `{"prepare":{"releaseId":"r","releaseGroup":"test","candidateRevision":"rev","admissionGeneration":"","sessionGeneration":"session"}}`},
		{"prepared missing session", `{"prepared":{"releaseId":"r","candidateRevision":"rev","planDigest":"digest","admissionGeneration":""}}`},
		{"nack missing reason", `{"nack":{"stage":"hello"}}`},
		{"activate missing revision", `{"activate":{"releaseId":"r","releaseGroup":"test","planDigest":"digest","sessionGeneration":"session"}}`},
		{"applied missing session", `{"applied":{"revision":"rev","planDigest":"digest"}}`},
		{"request admission missing session", `{"requestAdmission":{"revision":"rev","planDigest":"digest"}}`},
		{"admission granted missing generation", `{"admissionGranted":{"revision":"rev","planDigest":"digest","sessionGeneration":"session"}}`},
		{"drain missing instance", `{"drain":{"withdrawalId":"w","admissionGeneration":"a","sessionGeneration":"session"}}`},
		{"draining empty session", `{"draining":{"withdrawalId":"w","sessionGeneration":""}}`},
		{"instance drained missing withdrawal", `{"instanceDrained":{"sessionGeneration":"session"}}`},
		{"drained missing group", `{"drained":{"revision":"rev","planDigest":"digest","sessionGeneration":"session"}}`},
		{"refresh wrong scope field type", `{"refresh":{"refreshId":"f","scope":{"kind":"endpoints","poolUid":1,"bindingId":"binding"},"sessionGeneration":"session"}}`},
		{"refresh result missing version", `{"refreshResult":{"refreshId":"f","scope":{"kind":"revocations","releaseGroup":"test"},"digest":"digest","sessionGeneration":"session"}}`},
		{"snapshot invalid base64", `{"snapshot":{"scope":{"kind":"revocations","releaseGroup":"test"},"baseline":"1","version":"1","digest":"digest","payload":"not-base64","sessionGeneration":"session"}}`},
		{"delta missing predecessor", `{"delta":{"scope":{"kind":"config","releaseGroup":"test"},"baseline":"base","version":"2","digest":"digest","payload":"e30=","sessionGeneration":"session"}}`},
		{"resync missing stream kind", `{"resync":{"scope":{"releaseGroup":"test"},"reason":"delta_gap","sessionGeneration":"session"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := schema.Validate(jsonValue(t, tc.wire)); err == nil {
				t.Errorf("schema accepts %s", tc.wire)
			}
		})
	}
}

func TestSyncHTTPControlMessageOptionalWireFields(t *testing.T) {
	t.Parallel()
	schema := loadJSONSchema(t, syncHTTPContract+"controlMessage")
	for _, msg := range []syncv1.ControlMessage{
		{Hello: &syncv1.Hello{
			InstanceID: "dp", SyncVersions: []string{"future-sync"}, PlanVersions: []string{"future-plan"},
			StreamCursors:   []syncv1.StreamCursor{{Scope: syncv1.StreamScope{Kind: syncv1.StreamRevocations, ReleaseGroup: "test"}}},
			BuiltinVersions: []syncv1.ImplementationVersion{{Name: "routing", Version: "v1"}},
		}},
		{Nack: &syncv1.Nack{Stage: "hello", Reason: "no_common_plan_version"}},
		{Applied: &syncv1.Applied{Revision: "rev", PlanDigest: "opaque-digest", SessionGeneration: "session"}},
		{RequestAdmission: &syncv1.RequestAdmission{Revision: "rev", PlanDigest: "opaque-digest", SessionGeneration: "session"}},
		{Refresh: &syncv1.Refresh{
			RefreshID: "f", Scope: syncv1.StreamScope{Kind: syncv1.StreamRevocations, ReleaseGroup: "test"},
			SessionGeneration: "session", Partition: "legacy-partition",
		}},
		{RefreshResult: &syncv1.RefreshResult{
			RefreshID: "f", Scope: syncv1.StreamScope{Kind: syncv1.StreamRevocations, ReleaseGroup: "test"},
			Version: "1", Digest: "opaque-digest", SessionGeneration: "session", ViewOrDigest: []byte("{}"),
		}},
	} {
		raw, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(jsonValue(t, string(raw))); err != nil {
			t.Errorf("Go control message %s: %v", raw, err)
		}
	}
}

func TestSyncHTTPPlanShardsCarryFragments(t *testing.T) {
	t.Parallel()
	response := loadJSONSchema(t, syncHTTPContract+"response")
	planSchema := loadJSONSchema(t, "../../api/plan/v1/plan.schema.json")
	payload := []byte(readText(t, "testdata/static-chat/plan.json"))
	digest := syncv1.Digest(payload)
	var joined []byte
	middle := len(payload) / 2
	for index, shard := range [][]byte{payload[:middle], payload[middle:]} {
		wire, err := json.Marshal(map[string]any{
			"connectionId": "conn-1",
			"planShards": []map[string]any{{
				"releaseId": "release-1", "index": index, "total": 2, "digest": digest, "payload": shard,
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		value := jsonValue(t, string(wire)).(map[string]any)
		if err := response.Validate(value); err != nil {
			t.Fatalf("wire shard %d: %v", index, err)
		}
		shardValue := value["planShards"].([]any)[0].(map[string]any)
		decoded, err := base64.StdEncoding.DecodeString(shardValue["payload"].(string))
		if err != nil || !bytes.Equal(decoded, shard) {
			t.Fatalf("shard %d is not an exact base64 byte slice: %v", index, err)
		}
		if _, err := planv1.DecodeJSON(decoded); err == nil {
			t.Fatalf("standalone shard %d decoded as a complete plan", index)
		}
		joined = append(joined, decoded...)

		shardValue["payload"] = "not-base64"
		if err := response.Validate(value); err == nil {
			t.Errorf("schema accepts malformed base64 in shard %d", index)
		}
	}
	if !bytes.Equal(joined, payload) || syncv1.Digest(joined) != digest {
		t.Fatal("joined shard bytes do not match the wire digest")
	}
	plan, err := planv1.DecodeJSON(joined)
	if err != nil {
		t.Fatal(err)
	}
	if err := planSchema.Validate(jsonValue(t, string(joined))); err != nil {
		t.Fatalf("joined plan: %v", err)
	}
	canonical, err := plan.ComputeDigest()
	if err != nil || plan.Digest != canonical || plan.Digest == digest {
		t.Fatalf("plan digest = %s, canonical digest = %s, shard digest = %s, error = %v", plan.Digest, canonical, digest, err)
	}
}

func TestSyncHTTPUnsignedIntegersRemainExactNumbers(t *testing.T) {
	t.Parallel()
	request := loadJSONSchema(t, syncHTTPContract+"request")
	response := loadJSONSchema(t, syncHTTPContract+"response")
	const version uint64 = 10_000_000_000_000_000_001
	const generation uint64 = math.MaxUint64
	raw, err := json.Marshal(map[string]any{
		"connectionId": "conn-1",
		"callerKeys":   syncv1.CallerKeySnapshot{Version: version, Generation: generation},
		"callerKeyAuthority": syncv1.CallerKeyAuthority{
			Protocol: syncv1.CallerKeyAuthorityProtocol, Status: syncv1.CallerKeySyncSnapshot,
			Version: version, Generation: generation,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	wire := jsonValue(t, string(raw)).(map[string]any)
	if err := response.Validate(wire); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"callerKeys", "callerKeyAuthority"} {
		object := wire[field].(map[string]any)
		assertSyncNumericToken(t, object["version"], version)
		assertSyncNumericToken(t, object["generation"], generation)
	}
	var decoded struct {
		CallerKeys         syncv1.CallerKeySnapshot
		CallerKeyAuthority syncv1.CallerKeyAuthority
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.CallerKeys.Version != version || decoded.CallerKeyAuthority.Version != version ||
		decoded.CallerKeys.Generation != generation || decoded.CallerKeyAuthority.Generation != generation {
		t.Fatal("typed JSON decode lost high bits in the CallerKey proof or snapshot")
	}
	for _, vector := range []struct {
		wire string
		want uint64
	}{
		{`{"callerKeyVersion":9007199254740993}`, 1<<53 + 1},
		{`{"callerKeyVersion":10000000000000000001}`, version},
		{`{"callerKeyVersion":18446744073709551615}`, generation},
	} {
		value := jsonValue(t, vector.wire).(map[string]any)
		if err := request.Validate(value); err != nil {
			t.Errorf("request %s: %v", vector.wire, err)
		}
		assertSyncNumericToken(t, value["callerKeyVersion"], vector.want)
	}
	for _, invalid := range []string{`"10000000000000000001"`, `18446744073709551616`, `10000000000000000001.25`, `-1`, `null`} {
		if err := request.Validate(jsonValue(t, `{"callerKeyVersion":`+invalid+`}`)); err == nil {
			t.Errorf("schema accepts invalid CallerKey version %s", invalid)
		}
	}
}

func assertSyncNumericToken(t *testing.T, value any, want uint64) {
	t.Helper()
	number, ok := value.(json.Number)
	if !ok || string(number) != strconv.FormatUint(want, 10) {
		t.Fatalf("number token = %T %v, want exact unquoted %d", value, value, want)
	}
}

func TestSyncHTTPRevocationWatermarksRemainExactAfterBase64(t *testing.T) {
	t.Parallel()
	response := loadJSONSchema(t, syncHTTPContract+"response")
	const watermark uint64 = math.MaxUint64
	payload, err := json.Marshal(syncv1.RevocationSnapshot{
		ReleaseGroup: "test", Watermark: watermark,
		Records: []syncv1.RevocationRecord{{
			RequestID: "remove-key", Kind: syncv1.RevocationKindCredential, VersionID: "test/key@v1", Watermark: watermark - 1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(map[string]any{
		"connectionId": "conn-1",
		"messages": []syncv1.ControlMessage{{Snapshot: &syncv1.Snapshot{
			Scope:    syncv1.StreamScope{Kind: syncv1.StreamRevocations, ReleaseGroup: "test"},
			Baseline: "base", Version: strconv.FormatUint(watermark, 10), Digest: syncv1.Digest(payload),
			Payload: payload, SessionGeneration: "session",
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	value := jsonValue(t, string(wire))
	if err := response.Validate(value); err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Messages []syncv1.ControlMessage
	}
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	snapshot := decoded.Messages[0].Snapshot
	if snapshot.Version != strconv.FormatUint(watermark, 10) || snapshot.Digest != syncv1.Digest(snapshot.Payload) {
		t.Fatal("outer revocation cursor or payload digest changed")
	}
	fields := jsonValue(t, string(snapshot.Payload)).(map[string]any)
	assertSyncNumericToken(t, fields["watermark"], watermark)
	assertSyncNumericToken(t, fields["records"].([]any)[0].(map[string]any)["watermark"], watermark-1)
	var view syncv1.RevocationSnapshot
	if err := json.Unmarshal(snapshot.Payload, &view); err != nil {
		t.Fatal(err)
	}
	if view.Watermark != watermark || view.Records[0].Watermark != watermark-1 {
		t.Fatal("typed JSON decode lost high bits in a revocation watermark")
	}
}
