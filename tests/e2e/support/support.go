// Package support exposes shared local fixtures to end-to-end suites.
package support

import (
	"net/http"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

// Listener is a loopback :0 listener whose address remains reserved.
type Listener = testutil.HeldListener

// TempSQLite is an isolated SQLite fixture.
type TempSQLite = testutil.TempSQLite

// VirtualClock is a manually advanced test time source.
type VirtualClock = testutil.VirtualClock

// NewListener reserves a loopback address until the test starts a server.
func NewListener(t testing.TB) *Listener {
	t.Helper()
	return testutil.NewLoopbackListener(t)
}

// NewTempSQLite creates a temporary SQLite database with automatic cleanup.
func NewTempSQLite(t testing.TB) *TempSQLite {
	t.Helper()
	return testutil.NewTempSQLite(t)
}

// NewVirtualClock creates a manually advanced clock.
func NewVirtualClock(start time.Time) *VirtualClock {
	return testutil.NewVirtualClock(start)
}

// MockOpenAI is a running local OpenAI-compatible fixture.
type MockOpenAI struct {
	Mock     *mockopenai.Server
	Listener *Listener
	Server   *http.Server
	URL      string
}

// StartMockOpenAI starts a mock on an already-held loopback :0 listener.
func StartMockOpenAI(t testing.TB, options ...mockopenai.Option) *MockOpenAI {
	t.Helper()
	mock := mockopenai.New(options...)
	listener := NewListener(t)
	server := &http.Server{
		Handler:           mock.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	listener.Serve(t, server)
	return &MockOpenAI{
		Mock:     mock,
		Listener: listener,
		Server:   server,
		URL:      listener.URL(),
	}
}
