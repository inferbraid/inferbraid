package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/api/configjson"
)

// Run dispatches inferbraid Admin CLI subcommands and writes a JSON Result.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "missing admin command")
		printCLIUsage(stderr)
		return 2
	}
	command := args[0]
	switch command {
	case "apply", "preview", "publish", "status", "explain":
	case "help", "-h", "--help":
		printCLIUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown admin command %q\n", command)
		printCLIUsage(stderr)
		return 2
	}

	result, err := execute(context.Background(), command, args[1:], stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "%s: %v\n", command, err)
		return 2
	}
	payload, encodeErr := result.EncodeJSON()
	if encodeErr != nil {
		fmt.Fprintf(stderr, "encode result: %v\n", encodeErr)
		return 1
	}
	if _, err := fmt.Fprintln(stdout, string(payload)); err != nil {
		fmt.Fprintf(stderr, "write result: %v\n", err)
		return 1
	}
	return exitCodeFor(result)
}

func execute(ctx context.Context, command string, args []string, stderr io.Writer) (Result, error) {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	endpoint := fs.String("admin-url", envOr("INFERBRAID_ADMIN_URL", "http://127.0.0.1:9090"), "Admin API base URL")
	token := fs.String("admin-token", envOr("INFERBRAID_ADMIN_TOKEN", ""), "Admin bearer token")
	namespace := fs.String("namespace", adminv1.DefaultNamespace, "declaration namespace")
	releaseGroup := fs.String("release-group", adminv1.DefaultReleaseGroup, "target release group")
	baseRevision := fs.String("base-revision", "", "release base revision")
	releaseID := fs.String("release-id", "", "idempotent release ID")
	ifMatch := fs.String("if-match", "", "declaration concurrency token")
	resource := fs.String("resource", "", "apply resource kind: entry|route|pool|credential")
	name := fs.String("name", "", "resource name")
	entryID := fs.String("entry-id", "", "entry id for routes or explain")
	routeKey := fs.String("route-key", "", "route key")
	path := fs.String("path", "", "explain path")
	model := fs.String("model", "", "explain model")
	specFile := fs.String("file", "", "JSON request/spec file")
	wait := fs.Duration("wait", 0, "publish wait timeout (0 disables waiting)")
	poll := fs.Duration("poll-interval", 200*time.Millisecond, "publish poll interval")
	if err := fs.Parse(args); err != nil {
		return Result{}, err
	}

	client, err := New(Config{Endpoint: *endpoint, BearerToken: *token})
	if err != nil {
		return Result{}, err
	}

	switch command {
	case "apply":
		return runApply(ctx, client, applyFlags{
			namespace: *namespace,
			ifMatch:   *ifMatch,
			resource:  *resource,
			name:      *name,
			entryID:   *entryID,
			routeKey:  *routeKey,
			specFile:  *specFile,
		})
	case "preview":
		selections, err := loadSelections(*specFile)
		if err != nil {
			return Result{}, err
		}
		return client.Preview(ctx, PreviewOptions{
			ReleaseGroup: *releaseGroup,
			BaseRevision: *baseRevision,
			Selections:   selections,
		}), nil
	case "publish":
		selections, err := loadSelections(*specFile)
		if err != nil {
			return Result{}, err
		}
		return client.Publish(ctx, PublishOptions{
			ReleaseID:    *releaseID,
			ReleaseGroup: *releaseGroup,
			BaseRevision: *baseRevision,
			Selections:   selections,
			WaitTimeout:  *wait,
			PollInterval: *poll,
		}), nil
	case "status":
		return client.Status(ctx, StatusOptions{
			ReleaseID:    *releaseID,
			ReleaseGroup: *releaseGroup,
			BaseRevision: *baseRevision,
		}), nil
	case "explain":
		return client.Explain(ctx, ExplainOptions{
			Namespace: *namespace,
			EntryID:   *entryID,
			Path:      *path,
			Model:     *model,
		}), nil
	default:
		return Result{}, fmt.Errorf("unsupported command %q", command)
	}
}

type applyFlags struct {
	namespace string
	ifMatch   string
	resource  string
	name      string
	entryID   string
	routeKey  string
	specFile  string
}

func runApply(ctx context.Context, client *Client, flags applyFlags) (Result, error) {
	kind := strings.ToLower(strings.TrimSpace(flags.resource))
	if kind == "" {
		return Result{}, errors.New("--resource is required")
	}
	if flags.name == "" && kind != "route" {
		return Result{}, errors.New("--name is required")
	}
	raw, err := os.ReadFile(flags.specFile)
	if err != nil {
		return Result{}, fmt.Errorf("read --file: %w", err)
	}
	if kind == "entry" || kind == "route" || kind == "pool" {
		if err := configjson.Validate(raw); err != nil {
			return Result{}, fmt.Errorf("decode %s spec: %w", kind, err)
		}
	}
	switch kind {
	case "entry":
		var spec adminv1.EntrySpec
		if err := json.Unmarshal(raw, &spec); err != nil {
			return Result{}, fmt.Errorf("decode entry spec: %w", err)
		}
		return client.ApplyEntry(ctx, flags.namespace, flags.name, flags.ifMatch, spec), nil
	case "route":
		if flags.entryID == "" || flags.routeKey == "" {
			return Result{}, errors.New("--entry-id and --route-key are required for route apply")
		}
		var spec adminv1.ModelRouteSpec
		if err := json.Unmarshal(raw, &spec); err != nil {
			return Result{}, fmt.Errorf("decode route spec: %w", err)
		}
		return client.ApplyRoute(ctx, flags.namespace, flags.entryID, flags.routeKey, flags.ifMatch, spec), nil
	case "pool":
		var spec adminv1.BackendPoolSpec
		if err := json.Unmarshal(raw, &spec); err != nil {
			return Result{}, fmt.Errorf("decode pool spec: %w", err)
		}
		return client.ApplyPool(ctx, flags.namespace, flags.name, flags.ifMatch, spec), nil
	case "credential":
		var input adminv1.CredentialWrite
		if err := json.Unmarshal(raw, &input); err != nil {
			return Result{}, fmt.Errorf("decode credential write: %w", err)
		}
		result := client.ApplyCredential(ctx, flags.namespace, flags.name, flags.ifMatch, input)
		// Drop material from memory as soon as the call returns.
		for i := range input.Material {
			input.Material[i] = 0
		}
		return result, nil
	default:
		return Result{}, fmt.Errorf("unsupported --resource %q", flags.resource)
	}
}

func loadSelections(path string) ([]adminv1.ResourceSelection, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read selections --file: %w", err)
	}
	var wrapper struct {
		Selections []adminv1.ResourceSelection `json:"selections"`
	}
	if err := json.Unmarshal(raw, &wrapper); err == nil && len(wrapper.Selections) > 0 {
		return wrapper.Selections, nil
	}
	var selections []adminv1.ResourceSelection
	if err := json.Unmarshal(raw, &selections); err != nil {
		return nil, fmt.Errorf("decode selections: %w", err)
	}
	return selections, nil
}

func exitCodeFor(result Result) int {
	switch result.Outcome {
	case OutcomeApplied, OutcomePreviewOK, OutcomePublished, OutcomeConverged, OutcomeExplainStub:
		return 0
	case OutcomeCommitted, OutcomeNotConverged, OutcomeTimedOut:
		return 0
	case OutcomeConflict:
		return 3
	case OutcomeQueryFailed, OutcomeFailed, OutcomeError:
		return 1
	default:
		return 1
	}
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func printCLIUsage(w io.Writer) {
	fmt.Fprintf(w, `InferBraid Admin client commands

Usage:
  inferbraid apply --resource entry|route|pool|credential --name NAME --file SPEC.json [--namespace NS] [--if-match REV]
  inferbraid preview --release-group GROUP --base-revision REV --file selections.json
  inferbraid publish --release-id ID --release-group GROUP --base-revision REV --file selections.json [--wait DURATION]
  inferbraid status --release-id ID
  inferbraid explain --namespace NS --entry-id ID --path PATH [--model MODEL]

All commands print a machine-readable JSON result on stdout.
`)
}
