//go:build !unix

package hotreload

import (
	"errors"
	"net"
	"os"
)

func adoptInheritedListener() (net.Listener, *os.File, bool, error) {
	return nil, nil, false, nil
}

func adoptSystemdListener(int, bool) (net.Listener, bool, error) {
	return nil, false, nil
}

func dupListenerFile(net.Listener) (*os.File, error) {
	return nil, errors.New("hotreload: fd inheritance handoff is only supported on Unix platforms")
}

func fdInheritanceSupported() bool {
	return false
}
