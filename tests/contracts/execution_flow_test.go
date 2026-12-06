package contracts_test

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/anthropicmessages"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaichat"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/httpexec"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/pdexec"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type captureTransport struct {
	calls int
	input plugin.ExecuteInput
}

func (t *captureTransport) Execute(_ context.Context, in plugin.ExecuteInput) (plugin.ExecuteResult, error) {
	t.calls++
	t.input = in
	return plugin.ExecuteResult{
		StatusCode: 200,
		Body:       []byte(`{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"ok"}}]}`),
		SendEvidence: plugin.SendEvidence{
			State: plugin.SendStateSent, AllStepsNotSent: false, LastStep: "single",
		},
	}, nil
}

type transformFactory struct{}

func (transformFactory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name: "marker", Version: "v1", Category: plugin.CategoryTransform,
		Runtime: plugin.RuntimeBuiltin, Stages: []string{plugin.StagePreRoute},
		ConfigSchema: `{"type":"object","additionalProperties":false}`,
	}
}

func (transformFactory) Create(context.Context, []byte) (plugin.Instance, error) {
	return transformInstance{}, nil
}

type transformInstance struct{}

func (transformInstance) Close(context.Context) error { return nil }
func (transformInstance) Transform(_ context.Context, in plugin.TransformInput) (plugin.TransformResult, error) {
	headers := map[string]string{}
	maps.Copy(headers, in.Headers)
	headers["x-governed-transform"] = in.Stage
	return plugin.TransformResult{Headers: headers, Body: in.Body, Event: in.Event}, nil
}

func TestDecodeTransformExecutorEncodeFlowWithHostTransport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	request := []byte(`{"model":"gpt-test","messages":[{"role":"user","content":"hi"}]}`)
	protocolInstance, err := (openaichat.Factory{}).Create(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	decoder := protocolInstance.(plugin.Decoder)
	metaIn, err := decoder.Decode(ctx, request)
	if err != nil || metaIn.OperationID == "" {
		t.Fatalf("decode = %#v, %v", metaIn, err)
	}

	transport := &captureTransport{}
	r := registry.New()
	r.MustRegister(transformFactory{})
	r.MustRegister(httpexec.Factory{Transport: transport})
	host := pluginruntime.NewHost(r)
	snapshot, err := host.Prepare(ctx, pluginruntime.Plan{
		Revision: "rev-1",
		Mounts: []pluginruntime.MountSpec{
			{ID: "transform", PluginKey: "marker@v1", Stage: plugin.StagePreRoute, Config: []byte(`{}`)},
			{ID: "execute", PluginKey: "httpexec@builtin", Stage: plugin.StageExecute, Config: []byte(`{}`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Activate(snapshot); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })

	transformRef, err := host.Pin("transform")
	if err != nil {
		t.Fatal(err)
	}
	defer transformRef.Release()
	callCtx := plugin.CallContext{RequestID: "req-1", AttemptID: "attempt-1", Mode: plugin.CallModeLive}
	transformed, err := transformRef.Transform(plugin.WithCall(ctx, callCtx), callCtx, plugin.TransformInput{Body: request})
	if err != nil || transformed.Headers["x-governed-transform"] != plugin.StagePreRoute {
		t.Fatalf("transform = %#v, %v", transformed, err)
	}

	validated, err := plans.ValidatePickExecution(plugin.PickResult{
		PlanType:      plans.PlanHTTPSingleEndpointV1,
		ExecutionPlan: []byte(`{"schemaVersion":"http-single-endpoint/v1","targetId":"ep-1","generation":"g1"}`),
	}, plans.PlanHTTPSingleEndpointV1, plans.DefaultRegistry(), plans.GrantedPool{
		PoolID: "pool-1", Endpoints: map[string]string{"ep-1": "g1"},
	}, plugin.Candidate{ID: "ep-1", Generation: "g1"})
	if err != nil {
		t.Fatal(err)
	}
	executeInput := plugin.ExecuteInput{
		PlanType: validated.PlanType, PlanVersion: validated.PlanVersion,
		TargetID: validated.TargetID, TargetGeneration: validated.TargetGeneration,
		AttemptID: callCtx.AttemptID, Headers: transformed.Headers, Body: transformed.Body,
	}
	encodedBody, encodedHeaders, err := protocolInstance.(plugin.UpstreamEncoder).EncodeUpstream(ctx, executeInput)
	if err != nil {
		t.Fatal(err)
	}
	executeInput.Body = encodedBody
	executeInput.Headers = encodedHeaders

	executeRef, err := host.Pin("execute")
	if err != nil {
		t.Fatal(err)
	}
	defer executeRef.Release()
	result, err := executeRef.Execute(plugin.WithCall(ctx, callCtx), callCtx, executeInput)
	if err != nil || result.StatusCode != 200 {
		t.Fatalf("execute = %#v, %v", result, err)
	}
	if transport.calls != 1 || transport.input.TargetID != "ep-1" || transport.input.Headers["x-governed-transform"] == "" {
		t.Fatalf("host transport saw %#v", transport.input)
	}
	encoded, err := protocolInstance.(plugin.Encoder).Encode(ctx, result.StatusCode, result.Body)
	if err != nil || !strings.Contains(string(encoded), "chatcmpl-1") {
		t.Fatalf("encode = %s, %v", encoded, err)
	}
}

func TestCrossProtocolToolFlowAndResponseStateOwnership(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	chunk, err := json.Marshal(map[string]any{
		"choices": []any{map[string]any{
			"delta": map[string]any{
				"tool_calls": []any{map[string]any{
					"index": 0, "id": "call-1",
					"function": map[string]any{"name": "lookup", "arguments": `{"q":"a"}`},
				}},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sse := append([]byte("data: "), chunk...)
	sse = append(sse, []byte("\n\ndata: [DONE]\n\n")...)
	events, err := protocol.ChatEventsFromOpenAIToolSSE(sse)
	if err != nil || len(events) < 3 {
		t.Fatalf("tool events = %#v, %v", events, err)
	}
	if events[0].CallID != "call-1" || events[0].ToolName != "lookup" {
		t.Fatalf("tool start event = %#v", events[0])
	}
	anthropic, err := (anthropicmessages.Factory{}).Create(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, headers, err := anthropic.(plugin.UpstreamEncoder).EncodeUpstream(ctx, plugin.ExecuteInput{
		Body: []byte(`{"model":"claude","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(headers["Content-Type"], "application/json") || !strings.Contains(string(body), "input_schema") {
		t.Fatalf("cross-protocol upstream body = %s headers=%#v", body, headers)
	}
	if err := anthropicmessages.ValidateFamilyComboAgainstChat([]string{"messages", "tools", "tool_stream"}); err != nil {
		t.Fatalf("family combo: %v", err)
	}

	store := protocol.NewMemoryStateStore()
	firstDP := protocol.AuthScope{Namespace: "default", RouteKey: "chat", SubjectID: "user-1", Domain: "shared"}
	ref := protocol.StateRef{
		OpaqueID: "state-1", Domain: "shared", OwnerID: "user-1", Generation: "g1",
		ExpiresAt: time.Now().Add(time.Minute), AuthScope: firstDP,
	}
	if err := store.RegisterOutput(ctx, ref); err != nil {
		t.Fatal(err)
	}
	secondDP := store
	decision := protocol.ValidateInputRef(ctx, secondDP, ref, firstDP)
	if !decision.OK || !decision.UpstreamIntent {
		t.Fatalf("cross-DP state decision = %#v", decision)
	}
	other := firstDP
	other.SubjectID = "user-2"
	if decision := protocol.ValidateInputRef(ctx, secondDP, ref, other); decision.OK {
		t.Fatal("cross-subject state reference must be rejected")
	}
	expired := ref
	expired.OpaqueID = "state-2"
	expired.ExpiresAt = time.Now().Add(-time.Second)
	store.Put(expired)
	if decision := protocol.ValidateInputRef(ctx, secondDP, expired, firstDP); decision.OK {
		t.Fatal("expired state reference must not widen authorization")
	}
}

type pdTransport struct {
	reserves int
	steps    []string
	released int
}

func (t *pdTransport) Reserve(_ context.Context, plan plans.PrefillDecodeV1) ([]pdexec.Reservation, error) {
	t.reserves++
	return []pdexec.Reservation{
		{Role: plans.RolePrefill, EndpointID: plan.Prefill.EndpointID, Generation: plan.Prefill.Generation},
		{Role: plans.RoleDecode, EndpointID: plan.Decode.EndpointID, Generation: plan.Decode.Generation},
	}, nil
}

func (t *pdTransport) ExecuteStep(_ context.Context, step pdexec.StepRequest) (pdexec.StepResult, error) {
	t.steps = append(t.steps, step.Role)
	result := pdexec.StepResult{
		StatusCode: 200,
		SendEvidence: plugin.SendEvidence{
			State: plugin.SendStateSent, AllStepsNotSent: false, LastStep: step.Role,
		},
	}
	if step.Role == plans.RolePrefill {
		result.HandoffToken = "handoff-1"
	}
	return result, nil
}

func (t *pdTransport) Release(context.Context, []pdexec.Reservation) error {
	t.released++
	return nil
}

func TestPDHostExecutionUsesValidatedPlanAndControlledTransport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	transport := &pdTransport{}
	factory := pdexec.Factory{Transport: transport}
	instance, err := factory.Create(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = instance.Close(ctx) }()
	executor := instance.(interface {
		ExecuteValidated(context.Context, pdexec.ValidatedInput) (pdexec.Result, error)
	})
	plan := plans.PrefillDecodeV1{
		SchemaVersion: plans.PlanPrefillDecodeV1, PoolID: "pool-1",
		Prefill: plans.RoleBinding{Role: plans.RolePrefill, EndpointID: "prefill", Generation: "g2"},
		Decode:  plans.RoleBinding{Role: plans.RoleDecode, EndpointID: "decode", Generation: "g3"},
		Handoff: plans.HandoffSpec{EngineProtocol: plans.EngineMockPDV1},
	}
	result, err := executor.ExecuteValidated(ctx, pdexec.ValidatedInput{
		Plan: plan, AttemptID: "attempt-pd",
		Granted: plans.GrantedPool{
			PoolID: "pool-1", Endpoints: map[string]string{"prefill": "g2", "decode": "g3"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if transport.reserves != 1 || transport.released != 1 ||
		len(transport.steps) != 2 || transport.steps[0] != plans.RolePrefill || transport.steps[1] != plans.RoleDecode {
		t.Fatalf("PD transport steps = %#v reserves=%d released=%d", transport.steps, transport.reserves, transport.released)
	}
	if result.SendEvidence.State != plugin.SendStateSent {
		t.Fatalf("PD send evidence = %#v", result.SendEvidence)
	}

	invalid := transport
	plan.PoolID = "outside-pool"
	if _, err := executor.ExecuteValidated(ctx, pdexec.ValidatedInput{
		Plan: plan, Granted: plans.GrantedPool{PoolID: "pool-1", Endpoints: map[string]string{}},
	}); err == nil {
		t.Fatal("foreign pool plan must be rejected")
	}
	if invalid.reserves != transport.reserves {
		t.Fatal("invalid plan reached host transport")
	}
}

func TestIllegalPlanNeverReachesHostTransport(t *testing.T) {
	t.Parallel()
	transport := &captureTransport{}
	executor, err := (httpexec.Factory{Transport: transport}).Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = plans.ValidatePickExecution(plugin.PickResult{
		PlanType:      plans.PlanPrefillDecodeV1,
		ExecutionPlan: []byte(`{"schemaVersion":"prefill-decode/v1","poolId":"pool-1"}`),
	}, plans.PlanPrefillDecodeV1, plans.DefaultRegistry(), plans.GrantedPool{
		PoolID: "pool-1", Endpoints: map[string]string{"ep-1": "g1"},
	}, plugin.Candidate{ID: "ep-1", Generation: "g1"})
	if err == nil {
		t.Fatal("invalid PD plan must be rejected")
	}
	if _, err := executor.(plugin.UpstreamExecutor).Execute(context.Background(), plugin.ExecuteInput{
		PlanType: plans.PlanPrefillDecodeV1, TargetID: "ep-1",
	}); err == nil {
		t.Fatal("httpexec must reject a PD plan")
	}
	if transport.calls != 0 {
		t.Fatalf("illegal plan caused %d host transport sends", transport.calls)
	}
	encoded, err := json.Marshal(plugin.SendEvidence{State: plugin.SendStateNotSent, AllStepsNotSent: true})
	if err != nil || !strings.Contains(string(encoded), "allStepsNotSent") {
		t.Fatalf("send evidence contract = %s, %v", encoded, err)
	}
}
