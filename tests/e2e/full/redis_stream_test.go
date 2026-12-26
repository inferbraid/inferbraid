package full_test

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestRedisStreamAcrossRelease(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("IB_REDIS_E2E") != "1" {
		t.Skip("run the isolated Linux Redis fixture")
	}
	addr, _ := startQuotaRedis(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "addr"), []byte(addr), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("IB_QUOTA_PROBE", dir)
	quotaProcess(t, "/probe", "-test.run=^TestGatewayProbe$")
	awaitGovernance(t, func() bool { _, err := os.Stat(filepath.Join(dir, "quota.sock")); return err == nil })
	observers, unblock := startContinuousObservers(t, dir)
	startScore := func(v string) {
		socket := filepath.Join(dir, "score"+v+".sock")
		quotaProcess(t, "/score"+v, "-socket", socket)
		awaitGovernance(t, func() bool { _, err := os.Stat(socket); return err == nil })
	}
	startScore("1")
	host := startQuotaHost(t, dir, "v1", "example/rrl/v1")
	client := &http.Client{Timeout: 18 * time.Second}
	a, b := newQuotaStream(t, "from-A"), newQuotaStream(t, "from-B")
	urlA, urlB := startMock(t, a.server), startMock(t, b.server)
	set := putFullDeclarations(t, client, host.admin, urlA, urlB, "self_hosted")
	ns := host.admin + "/admin/v1/namespaces/default"
	register := func(name, version, impl, category, stage string) adminv1.ResourceSelection {
		rev := putDeclaration(t, client, ns+"/plugins/"+name+"/versions/"+version, "", adminv1.PluginVersionSpec{Category: category, Carrier: "grpc", ImplementationID: impl, Stages: []string{stage}})
		return adminv1.ResourceSelection{Kind: "PluginVersion", Namespace: "default", Name: name + "@" + version, Revision: rev}
	}
	sinks := make([]adminv1.ResourceSelection, 0, len(continuousSinks))
	mounts := make([]adminv1.PluginMount, 0, len(continuousSinks))
	for _, name := range continuousSinks {
		sinks = append(sinks, register(name, "v1", "example/"+name+"/1", "observer", "ConsumeEvents"))
		mounts = append(mounts, adminv1.PluginMount{Active: name + "@v1"})
	}
	scoreA := register("stream-score", "v1", "example/stream-score/1", "l2", "Score")
	scoreB := register("stream-score", "v2", "example/stream-score/2", "l2", "Score")
	setScore := func(score adminv1.ResourceSelection, id string) {
		set.poolA = putDeclaration(t, client, ns+"/pools/pool-a", set.poolA, adminv1.BackendPoolSpec{
			Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}, UpstreamAuth: "none",
			Capabilities:    map[string]string{"operation": "openai.chat", "streaming": "true"},
			StaticEndpoints: []adminv1.Endpoint{{ID: "a", Generation: "1", Address: urlA, Selectable: true}, {ID: "b", Generation: "1", Address: urlB, Selectable: true}},
			L2Pipeline:      adminv1.StagePipeline{Score: []adminv1.PluginMount{{Active: score.Name, Config: json.RawMessage(fmt.Sprintf(`{"preferredId":%q,"weight":1}`, id))}}, Pick: []adminv1.PluginMount{{Active: "pick@builtin", Config: json.RawMessage(`{"mode":"highest","inflightPenalty":0}`)}}},
		})
	}
	setScore(scoreA, "a")
	const secondKey = "synthetic-second"
	set.entry = putDeclaration(t, client, host.admin+"/admin/v1/namespaces/default/entries/chat", set.entry, adminv1.EntrySpec{
		ReleaseGroup: fullGroup, Listener: "data", Host: fullHost, PathPrefix: "/", MatchMode: "by_model",
		Protocol:        adminv1.PluginMount{Active: "openai-chat@builtin"},
		ObserverPlugins: mounts, PrimaryAuth: &adminv1.PluginMount{Active: "api-key@builtin", Config: json.RawMessage(fmt.Sprintf(`{"keys":{%q:"full-user",%q:"second-user"}}`, fullAPIKey, secondKey))},
	})
	plugin := registerQuota(t, client, host, "v1", "example/rrl/v1")
	v2 := registerQuota(t, client, host, "v2", "example/rrl/v2")
	initial := quotaRequest(t, client, host, &set, plugin, "pool-a", "")
	initial.Selections = append(append(initial.Selections, scoreA), sinks...)
	first := submitQuota(t, client, host, initial)
	wrongHost, err := http.NewRequestWithContext(t.Context(), http.MethodPost, host.dataURL+"/v1/chat/completions", strings.NewReader(`{"model":"mock-gpt","messages":[{"role":"user","content":"check"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	wrongHost.Host = "other.example.test"
	wrongHost.Header.Set("Authorization", "Bearer "+fullAPIKey)
	wrongHost.Header.Set("Content-Type", "application/json")
	rejected, err := client.Do(wrongHost)
	if err != nil {
		t.Fatal(err)
	}
	_ = rejected.Body.Close()
	if rejected.StatusCode != http.StatusNotFound || a.server.ChatRequests.Load() != 0 || b.server.ChatRequests.Load() != 0 {
		t.Fatal("wrong Host did not fail before inference")
	}
	redis := watchQuota(t, addr)
	a.open(t, client, host.dataURL, fullAPIKey)
	one := redis.held(t, "full-user")
	renewed := redis.waitRenew(t, one)
	t.Setenv("IB_QUOTA_V2", "1")
	quotaProcess(t, "/probe", "-test.run=^TestGatewayProbe$")
	awaitGovernance(t, func() bool { _, err := os.Stat(filepath.Join(dir, "second.sock")); return err == nil })
	setScore(scoreB, "b")
	candidate := quotaRequest(t, client, host, &set, v2, "pool-a", first)
	candidate.RequestID = "redis-score-v2"
	// Keep the registered v1 declaration in the full replacement. Only v2 is mounted.
	candidate.Selections = append(append(candidate.Selections, plugin, scoreA, scoreB), sinks...)
	failed := candidate
	failed.RequestID = "missing-v2"
	target := host.admin + "/admin/v1/releases"
	preview := adminRequest(t, client, http.MethodPost, target+"/preview", "", adminv1.PreviewRequest{RequestID: failed.RequestID, ReleaseGroup: fullGroup, BaseRevision: first, Selections: failed.Selections})
	defer preview.Body.Close()
	raw, _ := io.ReadAll(preview.Body)
	var plan adminv1.PreviewResponse
	if json.Unmarshal(raw, &plan) != nil || plan.PreviewRef == "" {
		t.Fatalf("failed candidate preview: %d %.300s", preview.StatusCode, raw)
	}
	failed.PreviewRef = plan.PreviewRef
	response := adminRequest(t, client, http.MethodPost, target, "", failed)
	raw, _ = io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != 202 {
		t.Fatalf("prepare submission: %d %.300s", response.StatusCode, raw)
	}
	awaitGovernance(t, func() bool {
		r := adminRequest(t, client, http.MethodGet, target+"/"+failed.RequestID, "", nil)
		defer r.Body.Close()
		var detail adminv1.Release
		return r.StatusCode == 200 && json.NewDecoder(r.Body).Decode(&detail) == nil && detail.ID == failed.RequestID && detail.State == "Failed"
	})
	waitAdmitted(t, client, host.admin, first)
	checkQuotaRoute(t, client, host.dataURL, secondKey, a, b, 2, 0)
	journal := filepath.Join(dir, "events")
	var prior string
	awaitGovernance(t, func() bool {
		data, err := os.ReadFile(journal)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 3 && fields[1] == "OnFinish" && fields[2] != one.id {
				prior = fields[2]
				return true
			}
		}
		return false
	})
	startScore("2")
	second := submitQuota(t, client, host, candidate)
	if first == second {
		t.Fatal("release did not advance")
	}
	b.open(t, client, host.dataURL, secondKey)
	two := redis.held(t, "second-user")
	if one.id == two.id {
		t.Fatal("shared lease identity")
	}
	b.finish(t)
	checkContinuousObservers(t, client, host, observers, unblock)
	// Require another successful renewal strictly after the second response.
	after := redis.held(t, "full-user")
	if after.id != one.id || after.expiry < renewed.expiry {
		t.Fatal("original lease changed during publish")
	}
	final := redis.waitRenew(t, after)
	// The score is Redis server time plus the configured 2600 ms TTL.
	for final.expiry-one.expiry <= 2600 {
		final = redis.waitRenew(t, final)
	}

	before := quotaEvents(t, journal, one.id, prior, two.id)
	old, current := before[one.id], before[two.id]
	if old.conn == current.conn || old.closed || old.released || !current.finished {
		t.Fatalf("unexpected state while K1 is held: %+v", before)
	}
	a.finish(t)
	awaitGovernance(t, func() bool { return quotaEvents(t, journal, one.id, prior, two.id)[one.id].closed })
	events := quotaEvents(t, journal, one.id, prior, two.id)
	old, current = events[one.id], events[two.id]
	if !old.finished || old.renewals < 2 || current.closed {
		t.Fatalf("unexpected final state: %+v", events)
	}
	previous := two
	previous.id = prior
	redis.checkRemovals(t, one, previous, two)
	if a.server.ChatRequests.Load() != 2 || b.server.ChatRequests.Load() != 1 {
		t.Fatal("expected exactly one inference on each backend")
	}
	// Replay the historical selection, which excludes unreferenced pool-b.
	initial.Selections = slices.DeleteFunc(initial.Selections, func(s adminv1.ResourceSelection) bool { return s.Kind == "BackendPool" && s.Name == "pool-b" })
	initial.RequestID = "redis-rollback"
	initial.BaseRevision = second
	restored := submitQuota(t, client, host, initial)
	if restored == first || restored == second {
		t.Fatal("rollback must create a new revision")
	}
	checkQuotaRoute(t, client, host.dataURL, secondKey, a, b, 3, 1)
	t.Logf("rollback revision %s, final calls A/B 3/1", restored)
	t.Logf("revisions %s -> %s, pre-rollback A/B calls 2/1, retired connection %s, current %s, renewals %d, one removal per lease", first, second, old.conn, current.conn, old.renewals)
}

func checkQuotaRoute(t *testing.T, client *http.Client, url, key string, a, b *quotaStream, wantA, wantB int64) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/v1/chat/completions", strings.NewReader(`{"model":"mock-gpt","messages":[{"role":"user","content":"check"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = fullHost
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	r, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if _, err := io.Copy(io.Discard, r.Body); err != nil || r.StatusCode != 200 || a.server.ChatRequests.Load() != wantA || b.server.ChatRequests.Load() != wantB {
		t.Fatalf("route status=%d calls=%d/%d err=%v", r.StatusCode, a.server.ChatRequests.Load(), b.server.ChatRequests.Load(), err)
	}
}

type quotaLifecycle struct {
	conn                       string
	renewals                   int
	released, finished, closed bool
}

// Replay each complete record in order. Describe-only connections never own a lease.
func quotaEvents(t *testing.T, path string, ids ...string) map[string]quotaLifecycle {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	events := map[string]quotaLifecycle{}
	for line := range strings.SplitSeq(string(data), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 {
			t.Fatalf("invalid probe event %q", line)
		}
		conn, method, id := fields[0], fields[1], fields[2]
		if method == "closed" {
			for key, event := range events {
				if event.conn == conn {
					if !event.finished || event.closed {
						t.Fatalf("premature or duplicate close: %s", data)
					}
					event.closed = true
					events[key] = event
				}
			}
			continue
		}
		event := events[id]
		if !slices.Contains(ids, id) || event.finished || (event.conn != "" && event.conn != conn) {
			t.Fatalf("unexpected lease or connection: %s", data)
		}
		switch {
		case method == "RequestAdmit" && event.conn == "":
			event.conn = conn
		case method == "RenewLease" && event.conn == conn && !event.released:
			event.renewals++
		case method == "ReleaseLease" && event.conn == conn && !event.released:
			event.released = true
		case method == "OnFinish" && event.released:
			event.finished = true
		default:
			t.Fatalf("unexpected lease RPC: %s", data)
		}
		events[id] = event
	}
	return events
}

type quotaStream struct {
	server  *mockopenai.Server
	barrier *mockopenai.Barrier
	marker  string
	reader  *bufio.Reader
}

func newQuotaStream(t *testing.T, marker string) *quotaStream {
	t.Helper()
	barrier := mockopenai.NewBarrier()
	t.Cleanup(barrier.Release)
	return &quotaStream{server: mockopenai.New(mockopenai.WithFinalFrameBarrier(barrier), mockopenai.WithStreamFrames(mockopenai.StreamFrame{Content: marker})), barrier: barrier, marker: marker}
}

func (s *quotaStream) open(t *testing.T, client *http.Client, url, key string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/v1/chat/completions", strings.NewReader(`{"model":"mock-gpt","stream":true,"messages":[{"role":"user","content":"hold"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = fullHost
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	s.reader = bufio.NewReader(resp.Body)
	line, err := s.reader.ReadString('\n')
	if err != nil || resp.StatusCode != 200 || !strings.HasPrefix(line, "data: ") || !strings.Contains(line, `"content":"`+s.marker+`"`) {
		t.Fatalf("first frame %d %q: %v", resp.StatusCode, line, err)
	}
	select {
	case <-s.barrier.Reached():
	case <-time.After(time.Second):
		t.Fatal("missing final frame barrier")
	}
}

func (s *quotaStream) finish(t *testing.T) {
	t.Helper()
	s.barrier.Release()
	tail, err := io.ReadAll(s.reader)
	if err != nil || strings.Count(string(tail), "[DONE]") != 1 || !strings.HasSuffix(strings.TrimSpace(string(tail)), "data: [DONE]") {
		t.Fatalf("invalid SSE end %q: %v", tail, err)
	}
	select {
	case <-s.server.FinalFrameWritten():
	case <-time.After(time.Second):
		t.Fatal("mock did not flush DONE")
	}
}

type quotaRedis struct {
	port    string
	monitor net.Conn
}

type quotaLease struct {
	subject, key, id string
	expiry           int64
}

func watchQuota(t *testing.T, addr string) *quotaRedis {
	t.Helper()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	var dialer net.Dialer
	c, err := dialer.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(c, "MONITOR\r\n"); err != nil {
		t.Fatal(err)
	}
	var ok [5]byte
	if _, err := io.ReadFull(c, ok[:]); err != nil || string(ok[:]) != "+OK\r\n" {
		t.Fatal("Redis monitor unavailable")
	}
	return &quotaRedis{port, c}
}

func (r *quotaRedis) run(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "redis-cli", append([]string{"-p", r.port, "--raw", "-e"}, args...)...).CombinedOutput() //nolint:gosec // Dedicated loopback Redis and fixture-owned commands only.
	if err != nil {
		t.Fatalf("redis-cli: %v %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *quotaRedis) held(t *testing.T, subject string) quotaLease {
	t.Helper()
	identity, err := json.Marshal([3]string{"default", "api-key", subject})
	if err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("inferbraid:quota:{%x}:active", sha256.Sum256(identity))
	// Reject a stale score even if the Redis key itself has not expired yet.
	const active = `local now=redis.call("TIME")
 return redis.call("ZRANGEBYSCORE",KEYS[1],"("..(now[1]*1000+math.floor(now[2]/1000)),"+inf","WITHSCORES")`
	fields := strings.Fields(r.run(t, "EVAL_RO", active, "1", key))
	if len(fields) != 2 || !strings.HasPrefix(fields[0], "rrl-") {
		t.Fatalf("expected one live lease for %s, got %v", subject, fields)
	}
	expiry, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return quotaLease{subject, key, fields[0], expiry}
}

func (r *quotaRedis) waitRenew(t *testing.T, prev quotaLease) quotaLease {
	t.Helper()
	var next quotaLease
	awaitGovernance(t, func() bool {
		next = r.held(t, prev.subject)
		if next.id != prev.id {
			t.Fatal("lease replaced")
		}
		return next.expiry > prev.expiry
	})
	return next
}

// The limiter checks owner and live score atomically before ZREM. OnFinish
// repeats the release script but must not remove the same member again.
func (r *quotaRedis) checkRemovals(t *testing.T, leases ...quotaLease) {
	t.Helper()
	r.run(t, "ECHO", "quota-end")
	scanner := bufio.NewScanner(r.monitor)
	counts := map[string]int{}
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasSuffix(line, `] "ECHO" "quota-end"`) {
			for _, lease := range leases {
				if r.run(t, "ZCARD", lease.key) != "0" {
					t.Fatal("active lease after finish")
				}
				if counts[lease.id] != 1 {
					t.Fatalf("actual removals for %s: %d", lease.subject, counts[lease.id])
				}
			}
			return
		}
		for _, lease := range leases {
			if strings.HasSuffix(line, fmt.Sprintf(` lua] "ZREM" %q %q`, lease.key, lease.id)) {
				counts[lease.id]++
			}
		}
	}
	t.Fatalf("incomplete Redis trace: %v", scanner.Err())
}
