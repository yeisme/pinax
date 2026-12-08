//go:build unix

package hotreload

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
)

const sdListenFDsStart = 3

func adoptInheritedListener() (net.Listener, *os.File, bool, error) {
	if os.Getenv(EnvInheritFlag) != "1" {
		return nil, nil, false, nil
	}

	lnFD := sdListenFDsStart
	if raw := strings.TrimSpace(os.Getenv(EnvListenerFD)); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < sdListenFDsStart {
			return nil, nil, true, fmt.Errorf("hotreload: invalid %s=%q", EnvListenerFD, raw)
		}
		lnFD = parsed
	}

	readyFD := sdListenFDsStart + 1
	if raw := strings.TrimSpace(os.Getenv(EnvReadyFD)); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < sdListenFDsStart {
			return nil, nil, true, fmt.Errorf("hotreload: invalid %s=%q", EnvReadyFD, raw)
		}
		readyFD = parsed
	}

	ln, err := adoptFDListener(lnFD, "hotreload-inherited-listener")
	if err != nil {
		return nil, nil, true, err
	}

	syscall.CloseOnExec(readyFD)
	readyPipe := os.NewFile(uintptr(readyFD), "hotreload-ready-pipe")

	// Clear handoff env vars so unrelated grandchildren do not inherit them.
	_ = os.Unsetenv(EnvInheritFlag)
	_ = os.Unsetenv(EnvListenerFD)
	_ = os.Unsetenv(EnvReadyFD)
	_ = os.Unsetenv(EnvParentPID)

	return ln, readyPipe, true, nil
}

func adoptSystemdListener(fdIndex int, unsetEnv bool) (net.Listener, bool, error) {
	pidRaw := strings.TrimSpace(os.Getenv("LISTEN_PID"))
	fdsRaw := strings.TrimSpace(os.Getenv("LISTEN_FDS"))
	if pidRaw == "" || fdsRaw == "" {
		return nil, false, nil
	}

	pid, err := strconv.Atoi(pidRaw)
	if err != nil || pid != os.Getpid() {
		return nil, false, nil
	}

	fds, err := strconv.Atoi(fdsRaw)
	if err != nil || fds < 1 {
		return nil, false, nil
	}
	if fdIndex < 0 || fdIndex >= fds {
		return nil, true, fmt.Errorf("hotreload: systemd LISTEN_FDS=%d does not include fd index %d", fds, fdIndex)
	}

	if unsetEnv {
		_ = os.Unsetenv("LISTEN_PID")
		_ = os.Unsetenv("LISTEN_FDS")
		_ = os.Unsetenv("LISTEN_FDNAMES")
	}

	ln, err := adoptFDListener(sdListenFDsStart+fdIndex, fmt.Sprintf("systemd-listen-fd-%d", fdIndex))
	if err != nil {
		return nil, true, err
	}
	return ln, true, nil
}

func adoptFDListener(fd int, name string) (net.Listener, error) {
	syscall.CloseOnExec(fd)
	f := os.NewFile(uintptr(fd), name)
	if f == nil {
		return nil, fmt.Errorf("hotreload: invalid inherited file descriptor %d", fd)
	}
	defer f.Close()

	ln, err := net.FileListener(f)
	if err != nil {
		return nil, fmt.Errorf("hotreload: adopt listener fd %d: %w", fd, err)
	}
	return ln, nil
}

// dupListenerFile duplicates the listener's file descriptor via syscall.Conn +
// syscall.Dup without calling (*net.TCPListener).File(), which would clear
// O_NONBLOCK on the shared open file description and could block Accept/Close
// on fallback or shutdown.
func dupListenerFile(ln net.Listener) (*os.File, error) {
	if sc, ok := ln.(syscall.Conn); ok {
		rawConn, err := sc.SyscallConn()
		if err != nil {
			return nil, fmt.Errorf("hotreload: access listener raw conn: %w", err)
		}
		var (
			dupFD  int
			dupErr error
		)
		ctrlErr := rawConn.Control(func(fd uintptr) {
			dupFD, dupErr = syscall.Dup(int(fd))
			if dupErr == nil {
				syscall.CloseOnExec(dupFD)
			}
		})
		if ctrlErr != nil {
			return nil, fmt.Errorf("hotreload: control listener fd: %w", ctrlErr)
		}
		if dupErr != nil {
			return nil, fmt.Errorf("hotreload: dup listener fd: %w", dupErr)
		}
		f := os.NewFile(uintptr(dupFD), "hotreload-listener")
		if f == nil {
			_ = syscall.Close(dupFD)
			return nil, errors.New("hotreload: failed to wrap duplicated listener fd")
		}
		return f, nil
	}

	type fileProvider interface {
		File() (*os.File, error)
	}
	fp, ok := ln.(fileProvider)
	if !ok {
		return nil, errors.New("hotreload: underlying listener does not support fd duplication")
	}
	f, err := fp.File()
	if err != nil {
		return nil, err
	}
	// Restore non-blocking mode on the shared open file description so the
	// parent netpoller remains interruptible on Close().
	_ = syscall.SetNonblock(int(f.Fd()), true)
	return f, nil
}

func fdInheritanceSupported() bool {
	return true
}
