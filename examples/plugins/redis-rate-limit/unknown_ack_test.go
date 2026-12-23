package main

import (
	"bufio"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Forward a real EVAL, then close the client connection only after reading
// Redis's success reply. The caller cannot tell whether admission committed.
func TestLostRedisAdmissionReply(t *testing.T) {
	store, _ := startIsolatedRedis(t)
	var lc net.ListenConfig
	proxy, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	reply := make(chan string, 1)
	go func() {
		client, err := proxy.Accept()
		if err != nil {
			return
		}
		defer client.Close()
		server, err := net.DialTimeout("tcp", store.addr, time.Second)
		if err != nil {
			return
		}
		defer server.Close()
		_ = server.SetDeadline(time.Now().Add(3 * time.Second))
		go func() { _, _ = io.Copy(server, client) }()
		line, _ := bufio.NewReader(server).ReadString('\n')
		reply <- strings.TrimSpace(line)
	}()
	a, b := newLeasePair(t, store, 2, 1, 5000)
	a.store = redisBackend{proxy.Addr().String()}
	if resp, err := admit(a, "one", "alice"); status.Code(err) != codes.Unavailable || resp.GetLease() != nil {
		t.Fatal(resp, err)
	}
	select {
	case line := <-reply:
		if !strings.HasPrefix(line, "+rrl-") {
			t.Fatal(line)
		}
		if got := admitMust(t, b, "two", "alice"); got.GetRejectCode() != "concurrent_exceeded" {
			t.Fatal(got)
		}
		lease := admitMust(t, b, "one", "alice").GetLease()
		id, _, _ := strings.Cut(line[1:], "@")
		if lease.GetId() != id {
			t.Fatal(lease, line)
		}
		release(t, b, lease)
		if got := admitMust(t, b, "two", "alice"); got.GetLease() == nil {
			t.Fatal(got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("missing Redis acknowledgement")
	}
}
