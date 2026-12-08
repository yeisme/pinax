//go:build unix

package hotreload

import (
	"errors"
	"os"
	"os/signal"
	"syscall"
)

func notifySIGHUP() (<-chan os.Signal, func()) {
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, syscall.SIGHUP)
	return ch, func() {
		signal.Stop(ch)
	}
}

func notifySIGUSR2() (<-chan os.Signal, func()) {
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, syscall.SIGUSR2)
	return ch, func() {
		signal.Stop(ch)
	}
}

func notifyShutdownSignals() (<-chan os.Signal, func()) {
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	return ch, func() {
		signal.Stop(ch)
	}
}

func terminateProcess(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	err := proc.Signal(syscall.SIGTERM)
	if errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}
