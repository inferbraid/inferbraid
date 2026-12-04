package pipeline_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestDefaultOrderIncludesRequestAdmitBeforeL1(t *testing.T) {
	t.Parallel()
	order := pipeline.DefaultOrder()
	admitIdx, l1Idx := -1, -1
	for i, s := range order {
		if s == pipeline.StageRequestAdmit {
			admitIdx = i
		}
		if s == pipeline.StageL1 {
			l1Idx = i
		}
	}
	if admitIdx < 0 || l1Idx < 0 || admitIdx >= l1Idx {
		t.Fatalf("request_admit must precede l1: admit=%d l1=%d order=%v", admitIdx, l1Idx, order)
	}
}

func TestRunRequiresPath(t *testing.T) {
	t.Parallel()
	r := pipeline.New()
	res, err := r.Run(context.Background(), &pipeline.Request{ID: "1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 404 {
		t.Fatalf("status = %d", res.StatusCode)
	}
}

func TestRunFoundationWithoutEndpointReturns501(t *testing.T) {
	t.Parallel()
	r := pipeline.New()
	res, err := r.Run(context.Background(), &pipeline.Request{ID: "1", Path: "/v1/chat"})
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 501 {
		t.Fatalf("status = %d", res.StatusCode)
	}
}

func TestRunExecuteWithTransport(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)

	r := pipeline.New()
	r.Transport = transport.NewHTTPClient(0)
	res, err := r.Run(context.Background(), &pipeline.Request{
		Path:     "/v1/chat",
		Method:   http.MethodPost,
		Endpoint: srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if res.SendState != plugin.SendStateSent {
		t.Fatalf("send_state = %q", res.SendState)
	}
}

func TestRunStageHook(t *testing.T) {
	t.Parallel()
	r := pipeline.New()
	var called bool
	r.Hooks = map[pipeline.StageName]pipeline.StageFunc{
		pipeline.StageAuth: func(context.Context, *pipeline.Request) error {
			called = true
			return nil
		},
	}
	_, err := r.Run(context.Background(), &pipeline.Request{Path: "/v1"})
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("auth hook not called")
	}
}

func TestRunStageHookError(t *testing.T) {
	t.Parallel()
	r := pipeline.New()
	r.Hooks = map[pipeline.StageName]pipeline.StageFunc{
		pipeline.StageL1: func(context.Context, *pipeline.Request) error {
			return errors.New("denied")
		},
	}
	res, err := r.Run(context.Background(), &pipeline.Request{Path: "/v1"})
	if err == nil {
		t.Fatal("expected error")
	}
	if res.StatusCode != 500 {
		t.Fatalf("status = %d", res.StatusCode)
	}
}
