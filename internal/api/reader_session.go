package api

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yeisme/pinax/internal/app"
	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
	"github.com/yeisme/pinax/pkg/localsession"
)

const (
	LocalSessionReadyEventV1Alpha1 = localsession.EventVersion
	sessionBootstrapMaxFrameBytes  = catalogschema.ReaderSessionBootstrapMaxFrame
	sessionDrainDeadline           = 5 * time.Second
	recoveryHandshakeDeadline      = 10 * time.Second
)

var sessionBootstrapDeadline = 10 * time.Second

type (
	SessionBootstrapFrame = localsession.Bootstrap
	SessionEvent          = localsession.Event
)

func readBoundedLine(r io.Reader, maxBytes int, allowEOF bool) ([]byte, error) {
	var line []byte
	one := make([]byte, 1)
	for {
		n, err := r.Read(one)
		if n > 0 {
			if one[0] == '\n' {
				return line, nil
			}
			line = append(line, one[0])
			if len(line) > maxBytes {
				return nil, fmt.Errorf("frame exceeds %d bytes", maxBytes)
			}
			continue
		}
		if err == io.EOF && allowEOF {
			return line, nil
		}
		return nil, err
	}
}

func ReadSessionBootstrap(reader io.Reader) (SessionBootstrapFrame, error) {
	line, err := readBoundedLine(reader, sessionBootstrapMaxFrameBytes, true)
	if err != nil {
		return SessionBootstrapFrame{}, err
	}
	frameBytes := strings.TrimRight(string(line), "\r\n \t")
	if frameBytes == "" {
		return SessionBootstrapFrame{}, fmt.Errorf("bootstrap frame is empty")
	}
	dec := json.NewDecoder(strings.NewReader(frameBytes))
	dec.DisallowUnknownFields()
	var frame SessionBootstrapFrame
	if dec.Decode(&frame) != nil {
		return SessionBootstrapFrame{}, fmt.Errorf("bootstrap frame is not valid closed JSON")
	}
	if _, err := dec.Token(); err != io.EOF {
		return SessionBootstrapFrame{}, fmt.Errorf("bootstrap frame has trailing content after the single JSON object")
	}
	if frame.SchemaVersion != catalogschema.LocalSessionBootstrapV1Alpha1 {
		return SessionBootstrapFrame{}, fmt.Errorf("unsupported bootstrap schema version")
	}
	if len(frame.Scopes) == 0 {
		return SessionBootstrapFrame{}, fmt.Errorf("at least one scope is required")
	}
	allowed := map[string]bool{app.ReaderScopeMetadata: true, app.ReaderScopeBody: true, app.ReaderScopeRelations: true, app.ReaderScopeAssets: true, app.WriterScopeCapture: true, app.WriterScopeEditor: true, app.WriterScopeOrganizer: true}
	seen, writerScope := map[string]bool{}, false
	for _, sc := range frame.Scopes {
		if !allowed[sc] {
			return SessionBootstrapFrame{}, fmt.Errorf("unknown scope in the allowlist request")
		}
		if seen[sc] {
			return SessionBootstrapFrame{}, fmt.Errorf("duplicate scope in the allowlist request")
		}
		seen[sc], writerScope = true, writerScope || app.IsWriterScope(sc)
	}
	switch {
	case writerScope && frame.Readonly:
		return SessionBootstrapFrame{}, fmt.Errorf("writer sessions must declare readonly=false")
	case !writerScope && !frame.Readonly:
		return SessionBootstrapFrame{}, fmt.Errorf("reader sessions are readonly; bootstrap cannot enable mutation")
	case len(frame.SessionNonce) < 16 || len(frame.SessionNonce) > 128:
		return SessionBootstrapFrame{}, fmt.Errorf("session_nonce must be 16-128 characters")
	case len(frame.Bearer) < 43 || len(frame.Bearer) > 64:
		return SessionBootstrapFrame{}, fmt.Errorf("bearer must be a 256-bit secret")
	case strings.TrimSpace(frame.BindingID) == "":
		return SessionBootstrapFrame{}, fmt.Errorf("binding_id is required")
	case strings.TrimSpace(frame.VaultRoot) == "":
		return SessionBootstrapFrame{}, fmt.Errorf("vault_root is required")
	}
	return frame, nil
}

func ReadSessionBootstrapWithDeadline(ctx context.Context, reader io.Reader) (SessionBootstrapFrame, error) {
	ch := make(chan struct {
		f   SessionBootstrapFrame
		err error
	}, 1)
	go func() {
		f, err := ReadSessionBootstrap(reader)
		ch <- struct {
			f   SessionBootstrapFrame
			err error
		}{f, err}
	}()
	deadline, cancel := context.WithTimeout(ctx, sessionBootstrapDeadline)
	defer cancel()
	select {
	case out := <-ch:
		return out.f, out.err
	case <-deadline.Done():
		return SessionBootstrapFrame{}, fmt.Errorf("bootstrap frame did not arrive within %s", sessionBootstrapDeadline)
	}
}

type ServeSupervisedSessionOptions struct {
	Service        *app.Service
	Frame          SessionBootstrapFrame
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Manifest       ManifestProvider
	RecoveryStdin  bool
}

func ServeSupervisedSession(ctx context.Context, options ServeSupervisedSessionOptions) error {
	vaultRoot := options.Frame.VaultRoot
	if abs, err := filepath.Abs(vaultRoot); err == nil {
		vaultRoot = abs
	}
	if info, err := os.Stat(vaultRoot); err != nil || !info.IsDir() {
		return sessionStartupFailure(options.Stdout, "session_vault_unavailable", "The selected vault root is not a readable directory")
	}
	if info, err := os.Stat(filepath.Join(vaultRoot, ".pinax")); err != nil || !info.IsDir() {
		return sessionStartupFailure(options.Stdout, "session_vault_invalid", "The selected vault root is not an initialized pinax vault")
	}
	sessions, err := NewReaderSessionStore()
	randID := make([]byte, 16)
	if err != nil || func() error { _, e := rand.Read(randID); return e }() != nil {
		return sessionStartupFailure(options.Stdout, "session_store_unavailable", "The reader session store could not start")
	}
	sessionID := "rss_" + hex.EncodeToString(randID)
	if sessions.Create(ReaderSession{SessionID: sessionID, BindingID: options.Frame.BindingID, Nonce: options.Frame.SessionNonce, Scopes: append([]string(nil), options.Frame.Scopes...), CreatedAt: time.Now().UTC()}, options.Frame.Bearer) != nil {
		return sessionStartupFailure(options.Stdout, "session_conflict", "The reader session could not be registered")
	}
	defer sessions.Revoke(sessionID)
	if options.RecoveryStdin && prepareSessionRecovery(ctx, options, sessions, sessionID, vaultRoot) != nil {
		return sessionStartupFailure(options.Stdout, "session_recovery_invalid", "The private recovery authorization handshake failed")
	}
	exposeGroups := []string{"reader"}
	if options.Frame.HasWriterScope() {
		exposeGroups = append(exposeGroups, "writer")
	}
	server := NewServerWithOptions(options.Service, vaultRoot, ServerOptions{ReaderSessions: sessions, ExposeGroups: exposeGroups, Manifest: options.Manifest})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return sessionStartupFailure(options.Stdout, "session_listen_failed", "The loopback listener could not start")
	}
	contractDigest := ""
	if options.Manifest != nil {
		if m, err := options.Manifest(); err == nil {
			contractDigest = m.Facts["digest"]
		}
	}
	readonly := !options.Frame.HasWriterScope()
	if err := writeSessionEvent(options.Stdout, SessionEvent{SchemaVersion: LocalSessionReadyEventV1Alpha1, Type: "ready", SessionID: sessionID, SessionNonce: options.Frame.SessionNonce, BindingID: options.Frame.BindingID, Address: "http://" + listener.Addr().String(), ContractDigest: contractDigest, Readonly: &readonly}); err != nil {
		_ = listener.Close()
		return err
	}
	httpServer := &http.Server{Handler: server.Handler(), ReadHeaderTimeout: 5 * time.Second}
	stdinClosed, illegalInput, drained, serveDone := make(chan struct{}), make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	closeStdin := sync.OnceFunc(func() { close(stdinClosed) })
	go func() {
		sc := bufio.NewScanner(options.Stdin)
		sc.Buffer(make([]byte, 64*1024), 64*1024)
		for sc.Scan() {
			if strings.TrimSpace(sc.Text()) != "" {
				illegalInput <- struct{}{}
				return
			}
		}
		if sc.Err() != nil {
			illegalInput <- struct{}{}
			return
		}
		closeStdin()
	}()
	go func() { <-ctx.Done(); closeStdin() }()
	go func() {
		defer close(drained)
		<-stdinClosed
		drain, cancel := context.WithTimeout(context.Background(), sessionDrainDeadline)
		defer cancel()
		if httpServer.Shutdown(drain) != nil {
			_ = httpServer.Close()
		}
	}()
	go func() {
		if err := httpServer.Serve(listener); err != nil && err != http.ErrServerClosed {
			_ = WriteSessionError(options.Stdout, "session_serve_failed", "The reader server stopped unexpectedly")
		}
		close(serveDone)
	}()
	select {
	case <-drained:
	case <-serveDone:
		<-drained
	case <-illegalInput:
		_ = httpServer.Close()
		_ = WriteSessionError(options.Stdout, "session_bootstrap_invalid", "The supervised session bootstrap channel received unexpected input after the single frame")
		return fmt.Errorf("session_bootstrap_invalid: unexpected input after the bootstrap frame")
	}
	return writeSessionEvent(options.Stdout, SessionEvent{SchemaVersion: LocalSessionReadyEventV1Alpha1, Type: "shutdown", SessionID: sessionID, BindingID: options.Frame.BindingID})
}

func prepareSessionRecovery(ctx context.Context, options ServeSupervisedSessionOptions, sessions *ReaderSessionStore, sessionID, root string) error {
	binding, err := sessions.PrepareRecovery(sessionID, root)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(options.Stdout).Encode(localsession.RecoveryChallenge{SchemaVersion: localsession.RecoveryChallengeVersion, Type: "recovery_challenge", SessionNonce: binding.SessionNonce, BindingID: binding.BindingID, VaultIdentityDigest: binding.VaultIdentityDigest}); err != nil {
		return err
	}
	deadline, cancel := context.WithTimeout(ctx, recoveryHandshakeDeadline)
	defer cancel()
	type res struct {
		frame []byte
		err   error
	}
	done := make(chan res, 1)
	go func() {
		f, err := readBoundedLine(options.Stdin, localsession.MaxRecoveryGrantBytes, false)
		done <- res{f, err}
	}()
	select {
	case <-deadline.Done():
		return errors.New("recovery_handshake_failed")
	case r := <-done:
		if r.err != nil || deadline.Err() != nil {
			return errors.New("recovery_handshake_failed")
		}
		return sessions.AuthorizeRecovery(sessionID, r.frame)
	}
}

func sessionStartupFailure(w io.Writer, code, msg string) error {
	_ = WriteSessionError(w, code, msg)
	return fmt.Errorf("%s: %s", code, msg)
}
func writeSessionEvent(w io.Writer, ev SessionEvent) error {
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}
func WriteSessionError(w io.Writer, code, msg string) error {
	return writeSessionEvent(w, SessionEvent{SchemaVersion: LocalSessionReadyEventV1Alpha1, Type: "error", Code: code, Message: msg})
}
