//go:build linux

package grpccarrier

import (
	"crypto/sha256"
	"debug/elf"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func verifyUDSPeer(conn net.Conn, endpoint Endpoint) (PeerIdentity, error) {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds peer is not a unix connection")
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds syscall conn: %w", err)
	}
	var (
		cred  *unix.Ucred
		opErr error
	)
	ctrlErr := raw.Control(func(fd uintptr) {
		cred, opErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if ctrlErr != nil {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds peercred control: %w", ctrlErr)
	}
	if opErr != nil {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds peercred: %w", opErr)
	}
	if cred == nil {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds peercred missing")
	}
	if endpoint.ExpectedPeerUID > 0 && cred.Uid != endpoint.ExpectedPeerUID {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds peer uid %d does not match expected %d", cred.Uid, endpoint.ExpectedPeerUID)
	}
	if endpoint.ExpectedPeerGID > 0 && cred.Gid != endpoint.ExpectedPeerGID {
		return PeerIdentity{}, fmt.Errorf("grpccarrier: uds peer gid %d does not match expected %d", cred.Gid, endpoint.ExpectedPeerGID)
	}
	return PeerIdentity{
		Transport: TransportUDS,
		UID:       cred.Uid,
		GID:       cred.Gid,
		PID:       cred.Pid,
	}, nil
}

// protected requires a root-managed tree. A supervisor must seal the socket
// directory before Prepare. Only the supervisor can remove or replace entries.
func protected(path string, socket bool) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("expected clean absolute installation path")
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		var st unix.Stat_t
		if err := unix.Lstat(dir, &st); err != nil {
			return fmt.Errorf("inspect installation directory: %w", err)
		}
		if st.Uid != 0 || st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&0o022 != 0 {
			return fmt.Errorf("unprotected installation directory")
		}
		if dir == "/" {
			break
		}
	}
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return fmt.Errorf("inspect installation: %w", err)
	}
	if socket && st.Mode&unix.S_IFMT == unix.S_IFSOCK {
		return nil
	}
	if !socket && st.Mode&unix.S_IFMT == unix.S_IFREG && st.Uid == 0 && st.Mode&0o022 == 0 {
		return nil
	}
	return fmt.Errorf("invalid installation file")
}

func (a Installation) verifyPeer(id PeerIdentity) error {
	if id.PID <= 0 || id.UID != a.PeerUID || int(id.UID) == os.Geteuid() {
		return fmt.Errorf("plugin requires dedicated process credentials")
	}
	if err := protected(a.Socket, true); err != nil {
		return err
	}
	path := filepath.Join(filepath.Dir(a.Socket), "plugin")
	if err := protected(path, false); err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open installed executable: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat installed executable: %w", err)
	}
	peer, err := os.Stat(fmt.Sprintf("/proc/%d/exe", id.PID))
	if err != nil {
		return fmt.Errorf("inspect plugin process: %w", err)
	}
	if !os.SameFile(info, peer) {
		return fmt.Errorf("unexpected plugin executable")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return fmt.Errorf("hash plugin executable: %w", err)
	}
	var r ReleaseManifest
	if err := json.Unmarshal(a.Manifest, &r); err != nil || fmt.Sprintf("%x", hash.Sum(nil)) != r.ArtifactSHA256 {
		return fmt.Errorf("plugin artifact digest mismatch")
	}
	// The initial dependency policy accepts only self-contained Linux binaries.
	image, err := elf.NewFile(file)
	if err != nil {
		return fmt.Errorf("inspect approved ELF: %w", err)
	}
	defer image.Close()
	for _, program := range image.Progs {
		if program.Type == elf.PT_INTERP {
			return fmt.Errorf("plugin requires an external loader")
		}
	}
	if image.SectionByType(elf.SHT_DYNAMIC) != nil {
		return fmt.Errorf("dynamic plugin dependencies are unsupported")
	}
	return nil
}
