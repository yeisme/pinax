package app

import (
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/yeisme/pinax/internal/domain"
)

var paneRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func setNonEmptyFacts(facts map[string]string, pairs ...string) {
	for i := 0; i+1 < len(pairs); i += 2 {
		if v := strings.TrimSpace(pairs[i+1]); v != "" {
			facts[pairs[i]] = v
		}
	}
}

func errProj(command string, err error) (domain.Projection, error) {
	return errorProjection(command, err), err
}

func cmdErr(code, message, hint string) *domain.CommandError {
	return &domain.CommandError{Code: code, Message: message, Hint: hint}
}

func cmdErrProj(command, code, message, hint string) (domain.Projection, error) {
	e := &domain.CommandError{Code: code, Message: message, Hint: hint}
	return domain.NewErrorProjection(command, e), e
}

func trimmedOr(value, fallback string) string {
	if v := strings.TrimSpace(value); v != "" {
		return v
	}
	return fallback
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func intFact(n int) string   { return strconv.Itoa(n) }
func boolFact(b bool) string { return strconv.FormatBool(b) }

func act(name, cmd string) domain.Action { return domain.Action{Name: name, Command: cmd} }

func acts(pairs ...string) []domain.Action {
	out := make([]domain.Action, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i] != "" && pairs[i+1] != "" {
			out = append(out, domain.Action{Name: pairs[i], Command: pairs[i+1]})
		}
	}
	return out
}

func okProj(cmd, summary string, data any, facts ...string) (domain.Projection, error) {
	p := domain.NewProjection(cmd, summary)
	setNonEmptyFacts(p.Facts, facts...)
	p.Data = data
	return p, nil
}

func projWith(cmd, summary string, data any, evidence []string, actions []domain.Action, facts ...string) (domain.Projection, error) {
	p := domain.NewProjection(cmd, summary)
	setNonEmptyFacts(p.Facts, facts...)
	p.Data, p.Evidence, p.Actions = data, evidence, actions
	return p, nil
}

func runSteps(fns ...func() error) error {
	for _, fn := range fns {
		if err := fn(); err != nil {
			return err
		}
	}
	return nil
}

func mustNonEmpty(val, code, msg, hint string) (string, error) {
	if v := strings.TrimSpace(val); v != "" {
		return v, nil
	}
	return "", cmdErr(code, msg, hint)
}

type appBail struct{ err error }

// hasErr treats a typed-nil pointer error (e.g. nil *domain.CommandError) as no error.
func hasErr(err error) bool {
	if err == nil {
		return false
	}
	v := reflect.ValueOf(err)
	return !(v.Kind() == reflect.Ptr && v.IsNil())
}
func checkErr(err error) {
	if hasErr(err) {
		panic(appBail{err})
	}
}
func must1[T any](v T, err error) T {
	if hasErr(err) {
		panic(appBail{err})
	}
	return v
}
func must2[A, B any](a A, b B, err error) (A, B) {
	if hasErr(err) {
		panic(appBail{err})
	}
	return a, b
}
func must3[A, B, C any](a A, b B, c C, err error) (A, B, C) {
	if hasErr(err) {
		panic(appBail{err})
	}
	return a, b, c
}
func runProj(cmd string, fn func() (domain.Projection, error)) (p domain.Projection, err error) {
	defer func() {
		if r := recover(); r != nil {
			if b, ok := r.(appBail); ok {
				p, err = errProj(cmd, b.err)
				return
			}
			panic(r)
		}
	}()
	p, err = fn()
	if err != nil && p.Command == "" {
		return errProj(cmd, err)
	}
	return p, err
}
func runVault(cmd, vaultPath string, ensure bool, fn func(root string) (domain.Projection, error)) (domain.Projection, error) {
	return runProj(cmd, func() (domain.Projection, error) {
		root := must1(cleanVaultPath(vaultPath))
		if ensure {
			checkErr(ensureVaultAssets(root))
		}
		return fn(root)
	})
}
func runErr(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if b, ok := r.(appBail); ok {
				err = b.err
				return
			}
			panic(r)
		}
	}()
	return fn()
}
