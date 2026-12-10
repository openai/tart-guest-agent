package vsock

import (
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

type listener struct {
	file *os.File
	port uint32
}

func Listen(port uint32) (net.Listener, error) {
	socketFD, err := newSocket(unix.AF_VSOCK)
	if err != nil {
		return nil, err
	}

	if err := unix.Bind(socketFD, &unix.SockaddrVM{
		CID:  unix.VMADDR_CID_ANY,
		Port: port,
	}); err != nil {
		_ = unix.Close(socketFD)
		return nil, err
	}

	if err := unix.Listen(socketFD, unix.SOMAXCONN); err != nil {
		_ = unix.Close(socketFD)
		return nil, err
	}

	listener := &listener{
		file: os.NewFile(uintptr(socketFD), "vsock"),
		port: port,
	}
	if runtime.GOOS == "darwin" {
		// Darwin can disconnect a VSOCK listener without waking read waiters.
		// Its write-side hangup must close the file to wake Accept.
		go listener.closeOnHangup()
	}

	return listener, nil
}

func (listener *listener) Accept() (net.Conn, error) {
	for {
		socketFD, err := acceptSocket(listener.file)
		if err != nil {
			return nil, err
		}

		peerName, err := unix.Getpeername(socketFD)
		if err != nil {
			_ = unix.Close(socketFD)
			// Darwin reports EINVAL for a socket that has been shut down.
			if err == unix.ENOTCONN || err == unix.EINVAL {
				continue
			}
			return nil, fmt.Errorf("failed to get a peer name for an AF_VSOCK connection %w", err)
		}

		peerNameVM, ok := peerName.(*unix.SockaddrVM)
		if !ok {
			_ = unix.Close(socketFD)
			return nil, errors.New("accepted a non-AF_VSOCK connection on an AF_VSOCK socket")
		}

		if peerNameVM.CID != unix.VMADDR_CID_HOST {
			_ = unix.Close(socketFD)
			continue
		}

		return &conn{
			file:       os.NewFile(uintptr(socketFD), "vsock"),
			localPort:  listener.port,
			remotePort: peerNameVM.Port,
		}, nil
	}
}

func (listener *listener) Addr() net.Addr {
	return &addr{port: listener.port}
}

func (listener *listener) Close() error {
	return listener.file.Close()
}

func (listener *listener) closeOnHangup() {
	defer listener.Close()

	raw, err := listener.file.SyscallConn()
	if err != nil {
		return
	}

	_ = raw.Write(func(fd uintptr) bool {
		fds := []unix.PollFd{{
			Fd:     int32(fd),
			Events: unix.POLLOUT,
		}}
		for {
			_, err := unix.Poll(fds, 0)
			if err != unix.EINTR {
				return err != nil || fds[0].Revents&unix.POLLHUP != 0
			}
		}
	})
}

func newSocket(domain int) (int, error) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()

	socketFD, err := unix.Socket(domain, unix.SOCK_STREAM, 0)
	if err != nil {
		return -1, err
	}
	unix.CloseOnExec(socketFD)

	if err := unix.SetNonblock(socketFD, true); err != nil {
		_ = unix.Close(socketFD)
		return -1, err
	}
	return socketFD, nil
}

func acceptSocket(file *os.File) (int, error) {
	raw, err := file.SyscallConn()
	if err != nil {
		return -1, err
	}

	var socketFD int
	var acceptErr error
	err = raw.Read(func(listenerFD uintptr) bool {
		syscall.ForkLock.RLock()
		defer syscall.ForkLock.RUnlock()

		for {
			socketFD, _, acceptErr = unix.Accept(int(listenerFD))
			if acceptErr != unix.EINTR && acceptErr != unix.ECONNABORTED {
				break
			}
		}
		if acceptErr == unix.EAGAIN {
			// Darwin VSOCK read waits can stall after the first connection.
			// Let gRPC retry EAGAIN there; other platforms wait for readiness.
			return runtime.GOOS == "darwin"
		}
		if acceptErr == nil {
			unix.CloseOnExec(socketFD)
		}
		return true
	})
	if err != nil {
		return -1, err
	}
	if acceptErr != nil {
		return -1, acceptErr
	}
	if err := unix.SetNonblock(socketFD, true); err != nil {
		_ = unix.Close(socketFD)
		return -1, err
	}
	return socketFD, nil
}
