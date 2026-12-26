package integration_test

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

type b1DP struct {
	id, direct, old string
	opt             app.ServeOptions
	proc            *processHandle
	edge            *httptest.Server
	cut, freeze     atomic.Bool
	beats, dropped  atomic.Int64
	lastProof       atomic.Pointer[time.Time]
	firstHello      atomic.Pointer[syncv1.Hello]
	keyGeneration   atomic.Uint64
}

func (d *b1DP) launch(t *testing.T) {
	d.old = ""
	d.proc, d.direct = startDataProcess(t, d.opt)
	u, _ := url.Parse(d.direct)
	d.edge = httptest.NewUnstartedServer(httputil.NewSingleHostReverseProxy(u))
	d.edge.EnableHTTP2 = true
	d.edge.StartTLS()
	t.Cleanup(d.edge.Close)
	d.edge.Client().Timeout = 35 * time.Second
}

// Restrict faults to the test exchange. Online mode drops only revocation
// messages, preserving CallerKey propagation and admission responses.
func b1Relay(t *testing.T, d *b1DP, cert *testutil.TestCertificates, control string) string {
	u, _ := url.Parse(control)
	proxy := httputil.NewSingleHostReverseProxy(u)
	proxy.Transport = mtlsClient(cert.ClientTLSConfigWithURIs(t, dpPeerURI(integrationGroup, d.id))).Transport
	proxy.ModifyResponse = func(r *http.Response) error {
		if r.StatusCode != 200 || !strings.HasSuffix(r.Request.URL.Path, "/exchange") {
			return nil
		}
		d.beats.Add(1)

		defer r.Body.Close()
		var fields map[string]json.RawMessage
		original, err := io.ReadAll(r.Body)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(original, &fields); err != nil {
			return err
		}
		var proof syncv1.CallerKeyAuthority
		if raw := fields["callerKeyAuthority"]; raw != nil {
			if err := json.Unmarshal(raw, &proof); err != nil {
				return err
			}
			if proof.Status == syncv1.CallerKeySyncUnchanged && proof.Generation > 0 && d.keyGeneration.Swap(proof.Generation) != proof.Generation {
				t.Logf("%s confirmed CallerKey generation=%d status=%s at=%s", d.id, proof.Generation, proof.Status, time.Now())
			}
		}
		var msgs []syncv1.ControlMessage
		if raw := fields["messages"]; raw != nil {
			if err := json.Unmarshal(raw, &msgs); err != nil {
				return err
			}
		}
		keep := msgs[:0]
		for _, m := range msgs {
			if m.RefreshResult != nil && m.RefreshResult.Scope.Kind == syncv1.StreamRevocations ||
				m.Snapshot != nil && m.Snapshot.Scope.Kind == syncv1.StreamRevocations ||
				m.Delta != nil && m.Delta.Scope.Kind == syncv1.StreamRevocations {
				if d.freeze.Load() {
					d.dropped.Add(1)
					continue
				}
				if m.RefreshResult != nil {
					now := time.Now()
					d.lastProof.Store(&now)
					t.Logf("%s refresh response session=%s watermark=%s at=%s", d.id, m.RefreshResult.SessionGeneration, m.RefreshResult.Version, now)
				}
			}
			keep = append(keep, m)
		}
		if len(keep) == len(msgs) {
			r.Body = io.NopCloser(bytes.NewReader(original))
			return nil
		}
		fields["messages"], err = json.Marshal(keep)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		r.ContentLength = int64(len(raw))
		r.Header.Del("Content-Length")
		return nil
	}
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d.cut.Load() {
			w.WriteHeader(503)
			return
		}
		// Replay only capabilities actually advertised by this test binary.
		if d.firstHello.Load() == nil && strings.HasSuffix(r.URL.Path, "/exchange") {
			raw, err := io.ReadAll(r.Body)
			_ = r.Body.Close()
			var exchange struct{ Messages []syncv1.ControlMessage }
			if err != nil || json.Unmarshal(raw, &exchange) != nil {
				w.WriteHeader(400)
				return
			}
			for _, m := range exchange.Messages {
				if m.Hello != nil && m.Hello.InstanceID == d.id {
					d.firstHello.CompareAndSwap(nil, m.Hello)
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		proxy.ServeHTTP(w, r)
	}))
	s.TLS = cert.ServerTLSConfig()
	s.StartTLS()
	t.Cleanup(s.Close)
	return s.URL
}

type b1Call struct {
	id, backend string
	start, stop time.Time
	canceled    bool
}
type b1Log struct {
	sync.Mutex
	calls   []*b1Call
	matched map[string]string
}

func (l *b1Log) backend(t *testing.T, name string, barrier *mockopenai.Barrier) string {
	m := mockopenai.New(mockopenai.WithStreamFrames(mockopenai.StreamFrame{Content: name + "-first"}), mockopenai.WithFinalFrameBarrier(barrier))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := &b1Call{id: r.Header.Get("X-Request-ID"), backend: name, start: time.Now()}
		l.Lock()
		l.calls = append(l.calls, c)
		l.Unlock()
		t.Logf("backend=%s id=%s start=%s", name, c.id, c.start)
		m.Handler().ServeHTTP(w, r)
		l.Lock()
		defer l.Unlock()
		c.stop = time.Now()
		c.canceled = r.Context().Err() != nil
		t.Logf("backend=%s id=%s stop=%s canceled=%t", name, c.id, c.stop, c.canceled)
	}))
	t.Cleanup(s.Close)
	return s.URL
}
func (l *b1Log) count() int { l.Lock(); defer l.Unlock(); return len(l.calls) }

type b1Flow struct {
	tcp  *net.TCPConn
	scan *bufio.Scanner
	call *b1Call
}

func (l *b1Log) request(t *testing.T, d *b1DP, path, key, token, backend string, status int, stream bool) *b1Flow {
	t.Helper()
	client, target := d.edge.Client(), d.edge.URL
	if path == "direct" {
		client = &http.Client{Timeout: 10 * time.Second}
		target = d.direct
	}
	if path == "new" {
		client = &http.Client{Timeout: 10 * time.Second, Transport: d.edge.Client().Transport.(*http.Transport).Clone()}
		defer client.CloseIdleConnections()
	}
	req := splitInferenceRequest(t, target, token)
	if stream {
		payload := `{"model":"mock-gpt","stream":true,"messages":[{"role":"user","content":"hold"}]}`
		req.Body = io.NopCloser(strings.NewReader(payload))
		req.ContentLength = int64(len(payload))
	}
	var conn string
	var tcp *net.TCPConn
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) { conn = i.Conn.LocalAddr().String(); tcp, _ = i.Conn.(*net.TCPConn) }}))
	n := l.count()
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if path == "old" {
		if d.old == "" {
			d.old = conn
		}
		if d.old != conn || conn == "" {
			t.Fatal("old connection lost")
		}
	} else if path == "new" && conn == d.old {
		t.Fatal("new connection reused")
	}

	id := res.Header.Get("X-Request-ID")
	t.Logf("%s %s conn=%s %s status=%d id=%s at=%s", d.id, path, conn, key, res.StatusCode, id, time.Now())
	if path == "old" && res.ProtoMajor != 2 {
		t.Fatal("expected HTTP/2")
	}
	f := &b1Flow{tcp: tcp, scan: bufio.NewScanner(res.Body)}
	if stream && res.StatusCode == 200 {
		t.Cleanup(func() { _ = res.Body.Close() })
		for {
			if !f.scan.Scan() {
				t.Fatal("missing first content")
			}
			if strings.Contains(f.scan.Text(), backend+"-first") {
				break
			}
		}
	} else {
		raw, e := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if e != nil || res.StatusCode != status {
			t.Fatalf("want %d got %d %s %v", status, res.StatusCode, raw, e)
		}
	}
	l.Lock()
	defer l.Unlock()
	if status == 200 {
		if len(l.calls) != n+1 || id == "" || l.calls[n].id != id || l.calls[n].backend != backend {
			t.Fatalf("expected one %s call with host ID %q, calls=%d", backend, id, len(l.calls)-n)
		}
		f.call = l.calls[n]
		l.matched[id] = key
	} else if len(l.calls) != n {
		t.Fatal("rejected request reached backend")
	}
	return f
}

func TestB1Local(t *testing.T) {
	if os.Getenv("IB_B1_LOCAL") != "1" {
		t.Skip("run bash tests/integration/b1-local.sh")
	}
	if exe, err := os.Executable(); err != nil || exe != "/fixture/b1" {
		t.Fatal("use the isolated B1 runner")
	}
	for _, name := range []string{"continuous", "forced", "online", "history", "history-delete", "r3-expired", "r3-lost", "r3-revoke", "r3-half"} {
		t.Run(name, func(t *testing.T) { b1Scenario(t, name) })
	}
}

func b1Scenario(t *testing.T, scenario string) {
	dir := t.TempDir()
	addr := reserveAddress(t)
	redisAddr := addr.Addr().String()
	_ = addr.Close()
	b1Run(t, "redis-server", "--bind", "127.0.0.1", "--port", strings.Split(redisAddr, ":")[1], "--dir", dir, "--save", "", "--appendonly", "no")
	dsn := isolatedPostgresDSN(t, "postgres://postgres@127.0.0.1:5432/b1?sslmode=disable")
	read := sessionEvidenceReader(t, dsn)
	cert := testutil.NewTestCertificates(t)
	catalog, _ := b1Plugins(t, redisAddr, false)
	cp, admin, control := startControlProcess(t, app.ServeOptions{Mode: "cp", StoreDSN: dsn, ReleaseGroup: integrationGroup,
		TLSCertFile: cert.ServerCertPath, TLSKeyFile: cert.ServerKeyPath, TLSCAFile: cert.CAPath,
		WrappingKeyFile:   writeFixture(t, dir, "wrapping.key", []byte("fixture-key-00000000000000000000")),
		AdminTokenFile:    writeFixture(t, dir, "admin.token", []byte(adminToken)),
		PluginCatalogFile: catalog, DevelopmentPlugins: true}, "control")
	waitProcessStatus(t, mtlsClient(cert.ClientTLSConfigWithURIs(t, peerURI+"probe")), admin+"/readyz", cp, 200)
	client := mtlsClient(cert.ClientTLSConfigWithURIs(t, peerURI+"admin"))
	assertStoreDriver(t, client, admin, "postgres")
	data := &http.Client{Timeout: 3 * time.Second}
	var recoverSocket func()
	ds := []*b1DP{{id: "dp-1"}, {id: "dp-2"}}
	var fault *r3Fault
	for i, d := range ds {
		pluginAddr := redisAddr
		if i == 0 && strings.HasPrefix(scenario, "r3-") {
			t.Setenv("IB_R3_EXPIRY", "1")
			fault = r3Proxy(t, redisAddr, scenario)
			pluginAddr = fault.addr
		}
		d.opt = dataPlaneOptions(t, d.id, integrationGroup, b1Relay(t, d, cert, control), cert)
		d.opt.Production = false
		d.opt.DevelopmentPlugins = true
		d.opt.PluginCatalogFile, recoverSocket = b1Plugins(t, pluginAddr, i == 1)
		d.opt.WriteTimeout = 35 * time.Second
		d.opt.RequestTimeout = 35 * time.Second
		d.launch(t)
		waitProcessStatus(t, data, d.direct+"/readyz", d.proc, 503)
	}
	redis := b1Watch(t, redisAddr)
	ns := admin + "/admin/v1/namespaces/default"
	keyURL := ns + "/caller-keys/k1"
	r := adminRequest(t, client, "PUT", keyURL, "", map[string]string{"subject": "first-user"})
	var k1 adminv1.CallerKeyWriteResponse
	if r.StatusCode != 200 || json.NewDecoder(r.Body).Decode(&k1) != nil || k1.Secret == "" {
		t.Fatalf("create K1 %d", r.StatusCode)
	}
	_ = r.Body.Close()
	l := &b1Log{matched: make(map[string]string)}
	t.Cleanup(func() {
		l.Lock()
		defer l.Unlock()
		seen := map[string]bool{}
		for _, c := range l.calls {
			if l.matched[c.id] == "" || c.id == "" || seen[c.id] || c.stop.Before(c.start) {
				t.Errorf("duplicate or incomplete backend attempt id=%s", c.id)
			}
			seen[c.id] = true
		}
	})
	final := mockopenai.NewBarrier()
	a, b := l.backend(t, "A", final), l.backend(t, "B", final)
	t.Cleanup(final.Release)
	refs := putDeclarations(t, client, admin, a)
	refs.Entry = putDeclaration(t, client, ns+"/entries/chat", refs.Entry, adminv1.EntrySpec{ReleaseGroup: integrationGroup, Listener: "data", Host: "chat.example.test", PathPrefix: "/",
		MatchMode: "by_model", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		PrimaryAuth: &adminv1.PluginMount{Active: "api-key@builtin", Config: json.RawMessage(`{"useGlobalKeys":true,"keys":{"fixture-split-caller-key":"second-user"}}`)}})
	refs.Route = putDeclaration(t, client, ns+"/entries/chat/routes/mock-gpt", refs.Route, adminv1.ModelRouteSpec{Model: "mock-gpt", OperationID: "openai.chat",
		Targets:              []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}},
		RequestAdmitPipeline: []adminv1.PluginMount{{Active: "rrl@v1", Config: json.RawMessage(`{"namespace":"default","maxRpm":100,"maxConcurrent":1,"leaseTtlMs":5000}`)}}})
	register := func(name, v, impl, cat, stage string) adminv1.ResourceSelection {
		rev := putDeclaration(t, client, ns+"/plugins/"+name+"/versions/"+v, "", adminv1.PluginVersionSpec{Category: cat, Carrier: "grpc", ImplementationID: impl, Stages: []string{stage}})
		return adminv1.ResourceSelection{Namespace: "default", Name: name + "@" + v, Kind: "PluginVersion", Revision: rev}
	}
	plugins := []adminv1.ResourceSelection{register("rrl", "v1", "example/rrl/v1", "l1", "RequestAdmit"),
		register("stream-score", "v1", "example/stream-score/1", "l2", "Score"),
		register("stream-score", "v2", "example/stream-score/2", "l2", "Score")}
	set := func(v, id string) {
		pool := poolDeclaration(a, upstreamModelA)
		pool.StaticEndpoints = []adminv1.Endpoint{{ID: "a", Generation: "1", Address: a, Selectable: true}, {ID: "b", Generation: "1", Address: b, Selectable: true}}
		pool.L2Pipeline = adminv1.StagePipeline{Score: []adminv1.PluginMount{{Active: "stream-score@" + v, Config: json.RawMessage(fmt.Sprintf(`{"preferredId":%q,"weight":1}`, id))}},
			Pick: []adminv1.PluginMount{{Active: "pick@builtin", Config: json.RawMessage(`{"mode":"highest","inflightPenalty":0}`)}}}
		refs.Pool = putDeclaration(t, client, ns+"/pools/pool-a", refs.Pool, pool)
	}
	submit := func(id, base string) string {
		selections := make([]adminv1.ResourceSelection, 0, 3+len(plugins))
		selections = append(selections, []adminv1.ResourceSelection{
			{Namespace: "default", Kind: "Entry", Name: "chat", Revision: refs.Entry},
			{Namespace: "default", Kind: "ModelRoute", Name: "mock-gpt", Revision: refs.Route},
			{Namespace: "default", Kind: "BackendPool", Name: "pool-a", Revision: refs.Pool},
		}...)
		p := b1Submit(t, client, admin, adminv1.ReleaseRequest{RequestID: id, ReleaseGroup: integrationGroup, BaseRevision: base, Selections: append(selections, plugins...)})

		return p.CandidateRevision
	}
	admitted := func(rev string) {
		s := waitControlStatus(t, read, client, admin, "both admitted "+rev, func(s controlStatus) bool { return s.admitted(rev) })
		t.Logf("sessions=%+v", s.members)
		for _, d := range ds {
			waitProcessStatus(t, data, d.direct+"/readyz", d.proc, 200)
		}
	}
	set("v1", "a")

	first := submit("initial", "")
	admitted(first)
	var deleteStart time.Time
	revoke := func() time.Time {
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		state := func() (uint64, string) {
			var generation uint64
			var revision string
			err := db.QueryRowContext(t.Context(), `SELECT revision::bigint,
 COALESCE((SELECT revision FROM objects WHERE namespace='default' AND kind='CallerKey' AND name='k1'),'')
 FROM objects WHERE namespace='' AND kind='CallerKey' AND name=''`).Scan(&generation, &revision)
			if err != nil {
				t.Fatal(err)
			}
			return generation, revision
		}
		before, rev := state()
		if rev != k1.Meta.Revision || rev == "" {
			t.Fatal("K1 revision mismatch before delete")
		}
		deleteStart = time.Now()
		res := adminRequest(t, client, "DELETE", keyURL, k1.Meta.Revision, nil)
		confirmed := time.Now()
		_ = res.Body.Close()
		if res.StatusCode != 204 {
			t.Fatalf("delete K1: %d", res.StatusCode)
		}
		after, rev := state()
		if rev != "" || after != before+1 {
			t.Fatalf("K1 deletion not committed generation=%d -> %d", before, after)
		}
		t.Logf("K1 DELETE start=%s response=%s PG generation=%d -> %d", deleteStart, confirmed, before, after)
		return confirmed
	}
	if strings.HasPrefix(scenario, "history") {
		initial := waitAdminJSON(t, client, admin+"/admin/v1/releases/initial", "read committed A selections", func(p adminv1.Release) bool { return p.CommittedAt != "" && p.CandidateRevision == first })
		if len(initial.Selections) != 5 {
			t.Fatalf("incomplete selection: %+v", initial.Selections)
		}
		recoverSocket()
		set("v2", "b")
		second := submit("upgrade", first)
		admitted(second)
		if scenario == "history-delete" {
			revoke()
		}
		target := admin + "/admin/v1/releases"
		req := adminv1.ReleaseRequest{RequestID: "historical", ReleaseGroup: integrationGroup, BaseRevision: second, Selections: initial.Selections}
		// A declared but unmounted scorer was absent from the committed plan.
		extra := append([]adminv1.ResourceSelection{}, initial.Selections...)
		extra = append(extra, plugins[2])
		before := read()
		denied := adminRequest(t, client, "POST", target+"/preview", "", adminv1.PreviewRequest{RequestID: "extra", ReleaseGroup: integrationGroup, BaseRevision: second, Selections: extra})
		defer denied.Body.Close()
		expectSplitRevocationStatus(t, denied, 403)
		after := read()
		if _, ok := after.Releases["extra"]; ok || len(after.Releases) != len(before.Releases) {
			t.Fatal("denied preview changed release ledger")
		}
		t.Log("six selections preview=403 submissions=0")
		admitted(second)
		for _, d := range ds {
			l.request(t, d, "old", "K2", callerToken, "B", 200, false)
		}
		restored := b1Submit(t, client, admin, req)
		if restored.CandidateRevision == first || restored.CandidateRevision == second {
			t.Fatal("historical revision reused")
		}
		admitted(restored.CandidateRevision)
		for _, d := range ds {
			l.request(t, d, "old", "K2", callerToken, "A", 200, false)
			if scenario == "history-delete" {
				l.request(t, d, "old", "K1", k1.Secret, "", 401, false)
			}
		}
		return
	}
	if fault != nil {
		fault.exercise(t, redis, l, ds, k1.Secret, final, func() time.Time { revoke(); return deleteStart })
		return
	}
	flow := l.request(t, ds[0], "old", "K1", k1.Secret, "A", 200, true)
	lease := redis.held(t, "first-user")
	renewed := redis.waitRenew(t, lease)
	t.Logf("Redis lease expiry ms %d -> %d", lease.expiry, renewed.expiry)
	l.request(t, ds[1], "old", "K1", k1.Secret, "", 429, false)
	t.Logf("original id=%s lease=%s", flow.call.id, lease.id)
	checkBoth := func(want string) {
		for _, d := range ds {
			l.request(t, d, "old", "K2", callerToken, want, 200, false)
		}
	}
	checkBoth("A")
	second := first
	if scenario == "continuous" {
		set("v2", "b")
		submit("missing", first)
		failed := waitAdminJSON(t, client, admin+"/admin/v1/releases/missing", "missing socket failed", func(p adminv1.Release) bool { return p.State == "Failed" })
		t.Logf("failed history=%+v issues=%+v", failed.History, failed.Issues)
		if failed.CommittedAt != "" {
			t.Fatal("failed prepare committed")
		}
		admitted(first)
		checkBoth("A")
		recoverSocket()
		second = submit("upgrade", first)
		admitted(second)
		checkBoth("B")
	}
	paths := []string{"old", "new", "direct"}
	blocked := func(d *b1DP) {
		for _, path := range paths {
			l.request(t, d, path, "K2", callerToken, "", 503, false)
			l.request(t, d, path, "K1", k1.Secret, "", 503, false)
		}
	}
	recovered := func(d *b1DP, want string) {
		for _, path := range paths {
			l.request(t, d, path, "K1", k1.Secret, "", 401, false)
			l.request(t, d, path, "K2", callerToken, want, 200, false)
		}
	}
	for _, d := range ds {
		want := "A"
		if scenario == "continuous" {
			want = "B"
		}
		for _, path := range []string{"new", "direct"} {
			l.request(t, d, path, "K2", callerToken, want, 200, false)
		}
	}
	start := time.Now()
	if scenario == "online" {
		ds[0].freeze.Store(true)
		beats := ds[0].beats.Load()
		b1Await(t, func() bool { return ds[0].beats.Load() > beats+1 })
		b1Await(t, func() bool {
			return ds[0].keyGeneration.Load() > 0 && ds[0].keyGeneration.Load() == ds[1].keyGeneration.Load()
		})
		prior := ds[0].keyGeneration.Load()
		generation := read().Members["dp-1"].SessionGeneration
		start = revoke()
		b1Await(t, func() bool { return ds[0].keyGeneration.Load() > prior && ds[1].keyGeneration.Load() > prior })
		for _, d := range ds {
			l.request(t, d, "old", "K1", k1.Secret, "", 401, false)
			l.request(t, d, "old", "K2", callerToken, "A", 200, false)
		}
		time.Sleep(time.Until(start.Add(5 * time.Second)))
		if ds[0].dropped.Load() == 0 || read().Members["dp-1"].SessionGeneration != generation {
			t.Fatal("missing frozen refresh or session changed")
		}
		assertHTTPStatus(t, data, ds[0].direct+"/readyz", "", 503)
		assertHTTPStatus(t, data, ds[1].direct+"/readyz", "", 200)
		if ds[0].beats.Load() <= beats+10 {
			t.Fatal("heartbeat stalled")
		}
		t.Logf("successful exchanges during freeze=%d", ds[0].beats.Load()-beats)
		blocked(ds[0])
		recovered(ds[1], "A")
	} else {
		t.Logf("sync cut at %s", start)
		for _, d := range ds {
			d.cut.Store(true)
		}
		for _, d := range ds {
			waitProcessStatus(t, data, d.direct+"/readyz", d.proc, 503)
			t.Logf("%s not ready after %v", d.id, time.Since(start))
			blocked(d)
		}
		if scenario == "continuous" {
			if current := redis.held(t, "first-user"); current.id != lease.id {
				t.Fatal("lease changed during publication")
			}
			final.Release()
		}
	}
	b1Await(t, func() bool { l.Lock(); defer l.Unlock(); return !flow.call.stop.IsZero() })
	if proof := ds[0].lastProof.Load(); proof != nil {
		t.Logf("last refresh response to backend stop=%v", flow.call.stop.Sub(*proof))
	}
	t.Logf("original id=%s stop delay=%v", flow.call.id, flow.call.stop.Sub(start))
	if scenario == "online" {
		t.Logf("K1 PG commit to backend stop lower=%s upper=%s", flow.call.stop.Sub(start), flow.call.stop.Sub(deleteStart))
		start = deleteStart
	}
	if flow.call.stop.After(start.Add(5 * time.Second)) {
		t.Error("backend stopped after 5s")
	}
	var done int
	var last string
	for flow.scan.Scan() {
		if line := strings.TrimSpace(flow.scan.Text()); line != "" {
			last = line
			if line == "data: [DONE]" {
				done++
			}
		}
	}
	t.Logf("original id=%s done=%d canceled=%v err=%v", flow.call.id, done, flow.call.canceled, flow.scan.Err())
	if scenario == "continuous" {
		if done != 1 || last != "data: [DONE]" || flow.scan.Err() != nil || flow.call.canceled {
			t.Fatal("original SSE missing normal end")
		}
	} else if done != 0 || !flow.call.canceled {
		t.Fatal("expected forced termination")
	}
	journal := filepath.Join(filepath.Dir(ds[0].opt.PluginCatalogFile), "events")
	counts := map[string]int{}
	b1Await(t, func() bool {
		raw, err := os.ReadFile(journal)
		if err != nil {
			t.Fatal(err)
		}
		clear(counts)
		for line := range strings.SplitSeq(string(raw), "\n") {
			f := strings.Fields(line)
			if len(f) == 3 && f[2] == lease.id {
				counts[f[1]]++
			}
		}
		return counts["OnFinish"] > 0
	})
	t.Logf("lease=%s callbacks=%v", lease.id, counts)
	if counts["RequestAdmit"] != 1 || counts["ReleaseLease"] != 1 || counts["OnFinish"] != 1 || counts["RenewLease"] < 1 || counts["failed"] != 0 {
		t.Error("invalid callback counts")
	}
	redis.checkRemovals(t, lease)
	t.Logf("lease=%s Redis removals=1", lease.id)
	if scenario == "online" {
		l.Lock()
		exposures := 0
		for _, c := range l.calls {
			if l.matched[c.id] == "K1" && !c.start.Before(deleteStart) {
				exposures++
			}
		}
		l.Unlock()
		t.Logf("observed new K1 backend calls since DELETE start=%d", exposures)
		if exposures != 0 {
			t.Fatal("unexpected K1 exposure")
		}
		ds[0].freeze.Store(false)
		waitProcessStatus(t, data, ds[0].direct+"/readyz", ds[0].proc, 200)
		recovered(ds[0], "A")
	}
	if scenario != "continuous" {
		return
	}
	revoke()
	old := read().Releases["upgrade"].PreparedACKs["dp-2"]
	stopProcess(t, ds[1].proc)
	b1Replay(t, cert, control, old, ds[1].firstHello.Load())
	ds[1].launch(t)
	waitProcessStatus(t, data, ds[1].direct+"/readyz", ds[1].proc, 503)
	blocked(ds[1])
	for i, d := range ds {
		d.cut.Store(false)
		waitProcessStatus(t, data, d.direct+"/readyz", d.proc, 200)
		s := read().Members[d.id]
		if !s.admitted(second) || s.SessionGeneration == old.SessionGeneration {
			t.Fatalf("bad recovery %+v", s)
		}
		t.Logf("recovered %+v", s)
		recovered(d, "B")
		if i == 0 {
			blocked(ds[1])
		}
	}
	admitted(second)
	refs.Pool = putDeclaration(t, client, ns+"/pools/pool-a", refs.Pool, poolDeclaration(a, upstreamModelA))
	restored := submit("restore", second)
	if restored == first || restored == second {
		t.Fatal("rollback reused revision")
	}
	admitted(restored)
	for _, d := range ds {
		recovered(d, "A")
	}
}

func b1Replay(t *testing.T, cert *testutil.TestCertificates, control string, old syncv1.Prepared, original *syncv1.Hello) {
	if old.SessionGeneration == "" {
		t.Fatal("missing original prepared ACK")
	}
	client := mtlsClient(cert.ClientTLSConfigWithURIs(t, dpPeerURI(integrationGroup, "dp-2")))
	var conn string
	exchange := func(m syncv1.ControlMessage) []syncv1.ControlMessage {
		raw, err := json.Marshal(map[string]any{"connectionId": conn, "messages": []syncv1.ControlMessage{m}})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), "POST", control+"/internal/control-sync/v1/exchange", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-InferBraid-Service-ID", "dp-2")
		req.Header.Set("X-InferBraid-Release-Group", integrationGroup)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out struct {
			ConnectionID string
			Messages     []syncv1.ControlMessage
			Admission    json.RawMessage
		}
		if json.NewDecoder(res.Body).Decode(&out) != nil || res.StatusCode != 200 || out.ConnectionID == "" || out.Admission != nil {
			t.Fatalf("invalid replay response: %d", res.StatusCode)
		}
		conn = out.ConnectionID
		return out.Messages
	}
	if original == nil || original.InstanceID != "dp-2" {
		t.Fatal("missing DP2 hello")
	}
	hello := exchange(syncv1.ControlMessage{Hello: original})
	if len(hello) == 0 || hello[0].HelloAck == nil || hello[0].HelloAck.SessionGeneration == old.SessionGeneration {
		t.Fatal("replacement session missing")
	}
	for _, m := range exchange(syncv1.ControlMessage{Prepared: &old}) {
		if m.Nack != nil && m.Nack.Reason == "stale_session" && m.Nack.ReleaseID == old.ReleaseID {
			t.Logf("old ACK rejected %s -> %s", old.SessionGeneration, hello[0].HelloAck.SessionGeneration)
			return
		}
	}
	t.Fatal("missing stale session NACK")
}

func b1Submit(t *testing.T, client *http.Client, admin string, req adminv1.ReleaseRequest) adminv1.Release {
	t.Helper()
	target := admin + "/admin/v1/releases"
	preview := adminRequest(t, client, "POST", target+"/preview", "", adminv1.PreviewRequest{RequestID: req.RequestID, ReleaseGroup: req.ReleaseGroup, BaseRevision: req.BaseRevision, Selections: req.Selections})
	defer preview.Body.Close()
	raw, err := io.ReadAll(preview.Body)
	var result adminv1.PreviewResponse
	if err != nil || preview.StatusCode != 200 || json.Unmarshal(raw, &result) != nil || result.PreviewRef == "" {
		t.Fatalf("%s preview status=%d body=%s err=%v", req.RequestID, preview.StatusCode, raw, err)
	}
	req.PreviewRef = result.PreviewRef
	post := adminRequest(t, client, "POST", target, "", req)
	defer post.Body.Close()
	var p adminv1.Release
	raw, err = io.ReadAll(post.Body)
	if err != nil || post.StatusCode != 202 || json.Unmarshal(raw, &p) != nil || p.ID != req.RequestID || p.PlanDigest == "" || p.CandidateRevision == "" {
		t.Fatalf("%s submit status=%d body=%s err=%v", req.RequestID, post.StatusCode, raw, err)
	}
	t.Logf("%s selections=%d preview=200 submit=202 base=%s revision=%s digest=%s", p.ID, len(req.Selections), req.BaseRevision, p.CandidateRevision, p.PlanDigest)
	return p
}
