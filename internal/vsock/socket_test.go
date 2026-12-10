//nolint:testpackage
package vsock

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

const socketTestTimeout = 5 * time.Second

func TestListenerRejectsGuestLocalConnections(t *testing.T) {
	if runtime.GOOS != darwinOS {
		t.Skip("requires a macOS guest with VSOCK loopback")
	}

	netListener, err := Listen(unix.VMADDR_PORT_ANY)
	if errors.Is(err, unix.ENODEV) || errors.Is(err, unix.ENOTSUP) ||
		errors.Is(err, unix.EAFNOSUPPORT) || errors.Is(err, unix.EPERM) {
		t.Skipf("VSOCK unavailable: %v", err)
	}
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, netListener.Close()) })
	listener, isListener := netListener.(*listener)
	require.True(t, isListener)

	raw, err := listener.file.SyscallConn()
	require.NoError(t, err)
	var cid int
	var address unix.Sockaddr
	var addressErr error
	require.NoError(t, raw.Control(func(fd uintptr) {
		cid, addressErr = unix.IoctlGetInt(int(fd), unix.IOCTL_VM_SOCKETS_GET_LOCAL_CID)
		if addressErr == nil {
			address, addressErr = unix.Getsockname(int(fd))
		}
	}))
	require.NoError(t, addressErr)
	require.Greater(t, cid, unix.VMADDR_CID_HOST)
	addressVM, isVMAddress := address.(*unix.SockaddrVM)
	require.True(t, isVMAddress)

	guestAddress := &unix.SockaddrVM{
		CID:  uint32(cid),
		Port: addressVM.Port,
	}

	for _, name := range []string{"connected peer", "closed peer"} {
		t.Run(name, func(t *testing.T) {
			socketFD, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM, 0)
			require.NoError(t, err)
			client := os.NewFile(uintptr(socketFD), "guest-local client")
			t.Cleanup(func() { _ = client.Close() })
			timeout := unix.NsecToTimeval(socketTestTimeout.Nanoseconds())
			require.NoError(t, unix.SetsockoptTimeval(socketFD, unix.SOL_SOCKET, unix.SO_SNDTIMEO, &timeout))
			require.NoError(t, unix.SetsockoptTimeval(socketFD, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &timeout))
			require.NoError(t, unix.Connect(socketFD, guestAddress))
			if name == "closed peer" {
				require.NoError(t, client.Close())
			}

			require.NoError(t, listener.file.SetReadDeadline(time.Now().Add(socketTestTimeout)))
			connection, err := listener.Accept()
			if connection != nil {
				_ = connection.Close()
			}
			require.ErrorIs(t, err, unix.EAGAIN, "reject the local peer and keep accepting")

			if name == "connected peer" {
				_, err = client.Read(make([]byte, 1))
				require.ErrorIs(t, err, io.EOF, "close the rejected socket")
			}
		})
	}
}

func TestListenerClosesOnHangup(t *testing.T) {
	for _, mode := range []string{"peer hangup", "listener close"} {
		t.Run(mode, func(t *testing.T) {
			file, path := newAcceptTestListener(t)
			dialer := net.Dialer{Timeout: socketTestTimeout}
			peer, err := dialer.DialContext(t.Context(), "unix", path)
			require.NoError(t, err)
			t.Cleanup(func() { _ = peer.Close() })

			fd, err := acceptSocket(file)
			require.NoError(t, err)
			listener := &listener{file: os.NewFile(uintptr(fd), "hangup test")}
			t.Cleanup(func() { _ = listener.Close() })

			stopped := make(chan struct{})
			go func() {
				listener.closeOnHangup()
				close(stopped)
			}()

			select {
			case <-stopped:
				t.Fatal("watcher stopped before hangup or close")
			case <-time.After(20 * time.Millisecond):
			}

			if mode == "peer hangup" {
				require.NoError(t, peer.Close())
			} else {
				require.NoError(t, listener.Close())
			}

			select {
			case <-stopped:
			case <-time.After(socketTestTimeout):
				t.Fatal("listener watcher did not stop")
			}

			_, err = listener.file.Stat()
			require.ErrorIs(t, err, os.ErrClosed)
		})
	}
}

func TestMain(m *testing.M) {
	if path := os.Getenv("TART_GUEST_AGENT_TEST_SOCKET_PATH"); path != "" {
		if err := checkInheritedSockets(path); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func checkInheritedSockets(path string) error {
	for value := range strings.SplitSeq(os.Getenv("TART_GUEST_AGENT_TEST_SOCKET_FDS"), ",") {
		socketFD, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid socket descriptor %q: %w", value, err)
		}

		address, err := unix.Getsockname(socketFD)
		if err != nil {
			continue
		}
		if address, ok := address.(*unix.SockaddrUnix); ok && address.Name == path {
			return fmt.Errorf("socket descriptor %d was inherited", socketFD)
		}
	}
	return nil
}

func TestSocketDescriptorsNotInherited(t *testing.T) {
	// Keep the path below Darwin's Unix-domain socket path limit.
	dir, err := os.MkdirTemp("", "vsock-") //nolint:usetesting
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.RemoveAll(dir)) })
	path := filepath.Join(dir, "listener.sock")
	socketFD, err := newSocket(unix.AF_UNIX)
	require.NoError(t, err)
	file := os.NewFile(uintptr(socketFD), "test listener")
	t.Cleanup(func() { require.NoError(t, file.Close()) })

	require.NoError(t, unix.Bind(socketFD, &unix.SockaddrUnix{Name: path}))
	require.NoError(t, unix.Listen(socketFD, unix.SOMAXCONN))
	requireSocketFlags(t, socketFD)

	deadline := 20 * time.Millisecond
	if runtime.GOOS == darwinOS {
		deadline = socketTestTimeout
	}

	require.NoError(t, file.SetReadDeadline(time.Now().Add(deadline)))
	_, err = acceptSocket(file)
	if runtime.GOOS == darwinOS {
		require.ErrorIs(t, err, unix.EAGAIN)
	} else {
		require.ErrorIs(t, err, os.ErrDeadlineExceeded)
	}
	require.NoError(t, file.SetReadDeadline(time.Time{}))

	dialer := net.Dialer{Timeout: socketTestTimeout}
	client, err := dialer.DialContext(t.Context(), "unix", path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	acceptedFD := acceptAfterFork(t, file)
	t.Cleanup(func() { require.NoError(t, unix.Close(acceptedFD)) })
	requireSocketFlags(t, acceptedFD)

	ctx, cancel := context.WithTimeout(t.Context(), socketTestTimeout)
	defer cancel()
	testExecutable, err := os.Executable()
	require.NoError(t, err)
	// #nosec G204 -- Re-execute the current test binary.
	cmd := exec.CommandContext(ctx, testExecutable)
	cmd.Env = append(os.Environ(),
		"TART_GUEST_AGENT_TEST_SOCKET_PATH="+path,
		fmt.Sprintf("TART_GUEST_AGENT_TEST_SOCKET_FDS=%d,%d", socketFD, acceptedFD),
	)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "child process: %s", output)
}

func acceptAfterFork(t *testing.T, file *os.File) int {
	t.Helper()

	type result struct {
		socketFD int
		err      error
	}
	accepted := make(chan result, 1)

	syscall.ForkLock.Lock()
	go func() {
		socketFD, err := acceptSocket(file)
		accepted <- result{socketFD: socketFD, err: err}
	}()

	select {
	case early := <-accepted:
		syscall.ForkLock.Unlock()
		if early.socketFD >= 0 {
			require.NoError(t, unix.Close(early.socketFD))
		}
		t.Fatalf("accept returned while ForkLock was held: %v", early.err)
	case <-time.After(100 * time.Millisecond):
		syscall.ForkLock.Unlock()
	}

	select {
	case accepted := <-accepted:
		require.NoError(t, accepted.err)
		return accepted.socketFD
	case <-time.After(socketTestTimeout):
		t.Fatal("accept did not finish after ForkLock was released")
		return -1
	}
}

func requireSocketFlags(t *testing.T, socketFD int) {
	t.Helper()

	flags, err := unix.FcntlInt(uintptr(socketFD), unix.F_GETFD, 0)
	require.NoError(t, err)
	require.NotZero(t, flags&unix.FD_CLOEXEC, "descriptor %d must be close-on-exec", socketFD)

	flags, err = unix.FcntlInt(uintptr(socketFD), unix.F_GETFL, 0)
	require.NoError(t, err)
	require.NotZero(t, flags&unix.O_NONBLOCK, "descriptor %d must be nonblocking", socketFD)
}
