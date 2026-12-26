package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/callerkeys"
	"github.com/inferbraid/inferbraid/internal/control/ownership"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

const recoveryLifetime = 5 * time.Minute

var errRecovery = errors.New("split recovery evidence unavailable or inconsistent")

// RecoveryCheckpoint must be held outside the target's rollback domain.
type RecoveryCheckpoint struct {
	Group, Generation string
	Issued            time.Time
	Root              [32]byte
	State             recoveryState
}

type recoveryState struct {
	Revision, PlanDigest string
	Watermark            uint64
	Ledger               [32]byte
	Keys                 callerkeys.RecoveryPoint
	NoKeys               bool
}

func readRecoveryState(ctx context.Context, st store.Store, group string) (recoveryState, error) {
	var state recoveryState
	lister, ok := st.(store.Lister)
	if !ok {
		return state, errRecovery
	}
	rows, err := lister.List(ctx, store.ListFilter{Kind: callerkeys.StoreKind})
	if err != nil {
		return state, errRecovery
	}
	state.NoKeys = len(rows) == 0
	if !state.NoKeys {
		state.Keys, err = callerkeys.ReadRecoveryPoint(ctx, st)
		if err != nil {
			return state, errRecovery
		}
	}
	coord, err := release.OpenCoordinator(ctx, group, st, nil)
	if err != nil {
		return state, errRecovery
	}
	gate := coord.Snapshot()
	state.Revision, state.PlanDigest = gate.CommittedRevision, gate.CommittedPlanDigest
	state.Watermark = gate.RevocationWatermark
	if state.NoKeys && state.Revision == "" && state.Watermark == 0 {
		// A missing source must never be mistaken for proof of an empty history.
		all, err := lister.List(ctx, store.ListFilter{})
		if err != nil || len(all) == 0 {
			return state, errRecovery
		}
	}
	snap, err := revocations.NewAuthority(st).Refresh(ctx, group, state.Watermark)
	if err != nil || snap.Watermark != state.Watermark || revocations.NewView(group, nil).ApplyPush(snap) != nil {
		return state, errRecovery
	}
	// Multiple requests can strengthen a single target. The projection
	// contains its latest record, not one record per request.
	var last uint64
	for _, r := range snap.Records {
		if r.Watermark <= last || r.ReleaseGroup != group || r.RequestID == "" {
			return state, errRecovery
		}
		last = r.Watermark
	}
	if last != state.Watermark {
		return state, errRecovery
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return state, errRecovery
	}
	state.Ledger = sha256.Sum256(raw)
	return state, nil
}

func recoveryRoot(path string) ([32]byte, *x509.CertPool, error) {
	raw, err := os.ReadFile(path)
	block, rest := pem.Decode(raw)
	if err != nil || block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return [32]byte{}, nil, errRecovery
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	now := time.Now()
	if err != nil || !cert.IsCA || cert.CheckSignatureFrom(cert) != nil || now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) {
		return [32]byte{}, nil, errRecovery
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return sha256.Sum256(raw), pool, nil
}

// ReadRecoveryCheckpoint captures a frozen independent source, never the target.
func ReadRecoveryCheckpoint(ctx context.Context, source store.Store, group, generation, caFile string) (RecoveryCheckpoint, error) {
	p := RecoveryCheckpoint{Group: group, Generation: generation, Issued: time.Now().UTC()}
	if group == "" || strings.TrimSpace(generation) == "" {
		return RecoveryCheckpoint{}, errRecovery
	}
	var err error
	p.Root, _, err = recoveryRoot(caFile)
	if err != nil {
		return RecoveryCheckpoint{}, err
	}
	p.State, err = readRecoveryState(ctx, source, group)
	if err != nil {
		return RecoveryCheckpoint{}, err
	}
	return p, nil
}

func (p RecoveryCheckpoint) current() bool {
	age := time.Since(p.Issued)
	return age >= 0 && age < recoveryLifetime && p.Group != "" && strings.TrimSpace(p.Generation) != "" && p.Root != [32]byte{}
}

type recoveryResponse struct {
	Challenge [32]byte
	Point     RecoveryCheckpoint
}

// ServeRecoveryWitness consumes one challenge on a deployment-protected Unix
// listener. The caller fences writers and owns the independent generation.
func ServeRecoveryWitness(ctx context.Context, listener net.Listener, source store.Store, checkpoint RecoveryCheckpoint) error {
	defer listener.Close()
	if listener.Addr().Network() != "unix" || !checkpoint.current() {
		return errRecovery
	}
	ctx, cancel := context.WithDeadline(ctx, checkpoint.Issued.Add(recoveryLifetime))
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	conn, err := listener.Accept()
	if err != nil {
		return errRecovery
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return errRecovery
	}
	response := recoveryResponse{Point: checkpoint}
	if _, err = io.ReadFull(conn, response.Challenge[:]); err != nil {
		return errRecovery
	}
	current, err := readRecoveryState(ctx, source, checkpoint.Group)
	if err != nil || current != checkpoint.State || !checkpoint.current() {
		return errRecovery
	}
	return json.NewEncoder(conn).Encode(response)
}

func privateParent(path string) bool {
	dir, err := os.Lstat(filepath.Dir(path))
	return filepath.IsAbs(path) && err == nil && dir.IsDir() && dir.Mode().Perm()&0o077 == 0
}

// A cold start cannot infer continuity from a restored Store. Only bootstrap
// without runtime state can proceed without a witness.
func bootstrapStore(ctx context.Context, st store.Store, opt ServeOptions) bool {
	lister, ok := st.(store.Lister)
	if !ok {
		return false
	}
	rows, err := lister.List(ctx, store.ListFilter{})
	if err != nil {
		return false
	}
	// A sibling CP may have just bound the initial operator. BindOperator
	// validates that same registry before either listener opens.
	return len(rows) == 0 || (len(rows) == 1 && opt.operatorToken != "" && rows[0].Key == ownership.RegistryKey())
}

func recoveryProof(ctx context.Context, st store.Store, opt ServeOptions) (RecoveryCheckpoint, error) {
	if opt.RecoverySocket == "" && opt.RecoveryGeneration == "" && bootstrapStore(ctx, st, opt) {
		return RecoveryCheckpoint{}, nil
	}
	if !privateParent(opt.RecoverySocket) || opt.RecoveryGeneration == "" {
		return RecoveryCheckpoint{}, errRecovery
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", opt.RecoverySocket)
	if err != nil {
		return RecoveryCheckpoint{}, errRecovery
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err = conn.SetDeadline(deadline); err != nil {
		return RecoveryCheckpoint{}, errRecovery
	}
	var challenge [32]byte
	rand.Read(challenge[:])
	if _, err = conn.Write(challenge[:]); err != nil {
		return RecoveryCheckpoint{}, errRecovery
	}
	var reply recoveryResponse
	if json.NewDecoder(io.LimitReader(conn, 8192)).Decode(&reply) != nil || reply.Challenge != challenge {
		return RecoveryCheckpoint{}, errRecovery
	}
	p := reply.Point
	if !p.current() || p.Group != opt.ReleaseGroup || p.Generation != opt.RecoveryGeneration {
		return RecoveryCheckpoint{}, errRecovery
	}
	root, _, err := recoveryRoot(opt.TLSCAFile)
	if err != nil || root != p.Root {
		return RecoveryCheckpoint{}, errRecovery
	}
	actual, err := readRecoveryState(ctx, st, opt.ReleaseGroup)
	if err != nil || actual != p.State {
		return RecoveryCheckpoint{}, errRecovery
	}
	return p, nil
}

func (p RecoveryCheckpoint) enable(ctx context.Context, st store.Store, opt ServeOptions, configs ...*tls.Config) bool {
	if p.Generation == "" {
		return bootstrapStore(ctx, st, opt)
	}
	root, pool, err := recoveryRoot(opt.TLSCAFile)
	if err != nil || root != p.Root {
		return false
	}
	actual, err := readRecoveryState(ctx, st, opt.ReleaseGroup)
	if err != nil || actual != p.State || !p.current() {
		return false
	}
	// Pin the verified root. Hot reload must not silently reintroduce old peers.
	for _, config := range configs {
		config.ClientCAs = pool
		config.GetConfigForClient = nil
	}
	return true
}

func recoveryReadOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "recovery_required"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func readPrivateRecoveryFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > 8192 {
		return nil, errRecovery
	}
	return os.ReadFile(path)
}

// RunRecoveryTool creates a protected checkpoint or consumes it for one CP.
func RunRecoveryTool(ctx context.Context, mode, dsnFile, group, generation, caFile, path, socket string) error {
	if (mode != "checkpoint" && mode != "witness") || !privateParent(path) {
		return errRecovery
	}
	raw, err := readPrivateRecoveryFile(dsnFile)
	if err != nil || strings.TrimSpace(string(raw)) == "" || path == "" {
		return errRecovery
	}
	dsn := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(dsn, "postgres://") && !strings.HasPrefix(dsn, "postgresql://") && !strings.HasPrefix(dsn, "mysql://") {
		// The ordinary SQLite opener creates missing files. A witness cannot.
		sourcePath := strings.TrimPrefix(dsn, "sqlite://")
		info, err := os.Stat(sourcePath)
		if err != nil || !filepath.IsAbs(sourcePath) || !info.Mode().IsRegular() || info.Size() == 0 {
			return errRecovery
		}
	}
	st, err := openControlStore(ctx, dsn)
	if err != nil {
		return errRecovery
	}
	defer st.Close(context.Background())
	switch mode {
	case "checkpoint":
		p, err := ReadRecoveryCheckpoint(ctx, st, group, generation, caFile)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("create recovery checkpoint: %w", err)
		}
		err = json.NewEncoder(f).Encode(p)
		closeErr := f.Close()
		return errors.Join(err, closeErr)
	case "witness":
		if !privateParent(socket) {
			return errRecovery
		}
		var p RecoveryCheckpoint
		data, err := readPrivateRecoveryFile(path)
		if err != nil || json.Unmarshal(data, &p) != nil || !p.current() || p.Generation != generation || p.Group != group {
			return errRecovery
		}
		if os.Remove(path) != nil {
			return errRecovery
		}
		l, err := (&net.ListenConfig{}).Listen(ctx, "unix", socket)
		if err != nil {
			return errRecovery
		}
		return ServeRecoveryWitness(ctx, l, st, p)
	default:
		return errRecovery
	}
}
