//go:build !unix

package hotreload

import (
	"os"
	"os/signal"
)

func notifySIGHUP() (<-chan os.Signal, func()) {
	return nil, func() {}
}

func notifySIGUSR2() (<-chan os.Signal, func()) {
	return nil, func() {}
}

func notifyShutdownSignals() (<-chan os.Signal, func()) {
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, os.Interrupt)
	return ch, func() {
		signal.Stop(ch)
	}
}

func terminateProcess(proc *os.Process) error {
	if proc == nil {
		return nil
	}
	err := proc.Kill()
	if err == os.ErrProcessDone {
		return nil
	}
	return err
}
