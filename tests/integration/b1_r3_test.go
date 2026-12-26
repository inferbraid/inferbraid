package integration_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

// The first DP is the only client. The limiter opens a new connection per
// operation. Forward its actual Lua script and keep the second renewal reply
// private until the test has independently read the active score.
type r3Fault struct {
	addr, server, scenario string
	renewals               int
	reply                  chan string
	proceed                chan struct{}
	release                chan []byte
}

func r3Proxy(t *testing.T, server, scenario string) *r3Fault {
	listener := reserveAddress(t)
	f := &r3Fault{addr: listener.Addr().String(), server: server, scenario: scenario, reply: make(chan string, 1), proceed: make(chan struct{}), release: make(chan []byte, 2)}
	done := make(chan struct{})
	ctx := t.Context()
	go func() {
		defer close(done)
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			err = f.forward(ctx, client)
			_ = client.Close()
			if err != nil && ctx.Err() == nil {
				t.Errorf("Redis relay: %v", err)
				return
			}
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-done })
	return f
}

// Decode only the fixture's fixed twelve bulk strings. Never log the script
// or its arguments. Keep the original bytes for a delayed release replay.
func (f *r3Fault) forward(ctx context.Context, client net.Conn) error {
	if err := client.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		return err
	}
	var wire bytes.Buffer
	in := bufio.NewReader(io.TeeReader(client, &wire))
	if header, err := in.ReadString('\n'); err != nil || header != "*12\r\n" {
		return fmt.Errorf("unexpected Redis command")
	}
	var fields [12]string
	for i := range fields {
		line, err := in.ReadString('\n')
		if err != nil {
			return err
		}
		n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(line), "$"))
		if err != nil || n < 0 || n > 16<<10 {
			return fmt.Errorf("invalid Redis argument length")
		}
		raw := make([]byte, n+2)
		if _, err := io.ReadFull(in, raw); err != nil {
			return err
		}
		fields[i] = string(raw[:n])
	}
	if fields[0] != "EVAL" || fields[2] != "4" || fields[9] != "5000" {
		return fmt.Errorf("unexpected limiter protocol")
	}
	if fields[7] == "release" {
		select {
		case f.release <- wire.Bytes():
		default:
			return fmt.Errorf("extra release")
		}
	}
	if fields[7] == "renew" {
		f.renewals++
	}
	inject := fields[7] == "renew" && f.renewals == 2
	if inject && f.scenario == "r3-expired" {
		// Lose only the ownership mapping. The orphaned score must still block
		// another admission until natural expiry. Redis itself returns expired.
		if reply, err := f.command(ctx, []byte("DEL "+fields[5]+"\r\n")); err != nil || reply != ":1" {
			return fmt.Errorf("owner removal failed")
		}
	}
	reply, err := f.command(ctx, wire.Bytes())
	if err != nil {
		return err
	}
	if inject {
		f.reply <- reply
		select {
		case <-f.proceed:
		case <-ctx.Done():
			return ctx.Err()
		}
		if f.scenario != "r3-expired" {
			return nil
		}
	}
	_, err = io.WriteString(client, reply+"\r\n")
	return err
}

func (f *r3Fault) command(ctx context.Context, wire []byte) (string, error) {
	dialer := net.Dialer{Timeout: time.Second}
	c, err := dialer.DialContext(ctx, "tcp", f.server)
	if err != nil {
		return "", err
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return "", err
	}
	if _, err := c.Write(wire); err != nil {
		return "", err
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	return strings.TrimSpace(line), err
}

func r3Journal(t *testing.T, d *b1DP, initial, confirmed b1Lease, failure string) {
	id := initial.id
	failed := 0
	var deadlines []string
	if failure != "" {
		failed = 1
	}
	t.Helper()
	counts := map[string]int{}
	b1Await(t, func() bool {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(d.opt.PluginCatalogFile), "events"))
		if err != nil {
			t.Fatal(err)
		}
		clear(counts)
		deadlines = deadlines[:0]
		for line := range strings.SplitSeq(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 5 && fields[0] == "deadline" && fields[2] == id {
				deadlines = append(deadlines, fields[1]+"="+fields[3]+"/"+fields[4])
			}
			if len(fields) == 3 && fields[2] == id {
				counts[fields[1]]++
			}
		}
		return counts["OnFinish"] == 1 && counts["failed"] >= failed
	})
	t.Logf("%s lease=%s callbacks=%v incoming=%v", d.id, id, counts, deadlines)
	if failed == 1 {
		want := fmt.Sprintf("RenewLease=%d/OK RenewLease=%d/%s ReleaseLease=%d/OK OnFinish=%d/OK", initial.expiry, confirmed.expiry, failure, confirmed.expiry, confirmed.expiry)
		if strings.Join(deadlines, " ") != want {
			t.Fatalf("wrong host deadline or status, want %s", want)
		}
	}
	if counts["RequestAdmit"] != 1 || counts["ReleaseLease"] != 1 || counts["failed"] != failed || failed == 1 && counts["RenewLease"] != 1 {
		t.Fatal("unexpected callback counts")
	}
}

func (f *r3Fault) exercise(t *testing.T, r *b1Redis, l *b1Log, ds []*b1DP, k1 string, final *mockopenai.Barrier, revoke func() time.Time) {
	path := "old"
	if f.scenario == "r3-half" {
		path = "direct"
	}
	flow := l.request(t, ds[0], path, "K1", k1, "A", 200, true)
	initial := r.held(t, "first-user")
	confirmed := r.waitRenew(t, initial)
	l.request(t, ds[1], "old", "K1", k1, "", 429, false)
	var reply string
	select {
	case reply = <-f.reply:
	case <-time.After(4 * time.Second):
		t.Fatal("second renewal missing")
	}
	server := r.held(t, "first-user")
	if server.id != confirmed.id {
		t.Fatal("lease identity changed")
	}
	natural := ""
	if f.scenario == "r3-expired" {
		if reply != "+expired" || server != confirmed {
			t.Fatal("expected definite renewal rejection and unchanged score")
		}
		natural = server.id
	} else if reply != fmt.Sprintf("+%s@%d", server.id, server.expiry) || server.expiry <= confirmed.expiry {
		t.Fatal("Redis did not commit the unacknowledged renewal")
	}
	t.Logf("scenario=%s id=%s lease=%s initial=%d confirmed=%d server=%d", f.scenario, flow.call.id, server.id, initial.expiry, confirmed.expiry, server.expiry)
	l.request(t, ds[1], "old", "K1", k1, "", 429, false)
	trigger := time.Now()
	if f.scenario == "r3-half" {
		if flow.tcp == nil {
			t.Fatal("missing direct TCP connection")
		}
		if err := flow.tcp.CloseWrite(); err != nil {
			t.Fatal(err)
		}
	}
	if f.scenario == "r3-revoke" {
		trigger = revoke()
	}
	// Keep the renewal unanswered during revocation or TCP half-close.
	concurrent := f.scenario == "r3-revoke" || f.scenario == "r3-half"
	if !concurrent {
		close(f.proceed)
	}
	b1Await(t, func() bool { l.Lock(); defer l.Unlock(); return !flow.call.stop.IsZero() })
	if concurrent {
		close(f.proceed)
	}
	stop := flow.call.stop
	cutoff := time.UnixMilli(confirmed.expiry).Add(-2200 * time.Millisecond)
	t.Logf("id=%s trigger=%s stop=%s elapsed=%v last-confirmed cutoff=%s margin=%v", flow.call.id, trigger, stop, stop.Sub(trigger), cutoff, cutoff.Sub(stop))
	if !flow.call.canceled || stop.Before(trigger) || stop.After(cutoff) || stop.Sub(trigger) > 2*time.Second {
		t.Fatal("backend did not stop within the confirmed window")
	}
	for flow.scan.Scan() {
		if strings.Contains(flow.scan.Text(), "[DONE]") {
			t.Fatal("canceled stream completed normally")
		}
	}
	failure := "Unavailable"
	if natural != "" {
		failure = "NotFound"
	}
	r3Journal(t, ds[0], initial, confirmed, failure)
	if len(f.release) != 2 {
		t.Fatal("missing cleanup operations")
	}
	late := <-f.release
	l.request(t, ds[1], "old", "K2", callerToken, "A", 200, false)
	if natural != "" {
		if r.held(t, server.subject) != confirmed {
			t.Fatal("orphan score lost before expiry")
		}
		l.request(t, ds[1], "old", "K1", k1, "", 429, false)
		b1Await(t, func() bool { return r.run(t, "ZCARD", server.key) == "0" })
		if time.Now().Before(time.UnixMilli(server.expiry)) {
			t.Fatal("early quota reuse")
		}
	} else if r.run(t, "ZCARD", server.key) != "0" {
		t.Fatal("unreleased server lease")
	}
	if f.scenario == "r3-revoke" {
		b1Await(t, func() bool { return ds[0].keyGeneration.Load() == 3 && ds[1].keyGeneration.Load() == 3 })
		for _, d := range ds {
			l.request(t, d, "old", "K1", k1, "", 401, false)
		}
		r.checkRemovals(t, server)
		return
	}
	replacement := l.request(t, ds[1], "old", "K1", k1, "A", 200, true)
	next := r.held(t, server.subject)
	if next.id == server.id || replacement.call.start.Before(stop) {
		t.Fatal("overlapping or reused lease")
	}
	if ack, err := f.command(t.Context(), late); err != nil || ack != "+released" || r.held(t, server.subject) != next {
		t.Fatal("late release affected the replacement")
	}
	t.Logf("old release replayed after stop, replacement=%s id=%s", next.id, replacement.call.id)
	l.request(t, ds[1], "old", "K1", k1, "", 429, false)
	final.Release()
	done := 0
	for replacement.scan.Scan() {
		if replacement.scan.Text() == "data: [DONE]" {
			done++
		}
	}
	if done != 1 || replacement.scan.Err() != nil {
		t.Fatal("replacement SSE did not finish once")
	}
	r3Journal(t, ds[1], next, next, "")
	r.checkRemovalCounts(t, natural, server, next)
}
