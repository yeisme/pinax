package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/yeisme/cli-kit/uxkit"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/cli"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/sqlitedsn"
)

var (
	version = uxkit.CanonicalVersion
	commit  = "unknown"
	builtAt = "unknown"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	args := os.Args[1:]
	root := newRootCommandForArgs(args)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	sqlitedsn.CloseAll()
	if err != nil {
		var commandErr *domain.CommandError
		if !errors.As(err, &commandErr) {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(cli.ExitCode(err))
	}
}

func newRootCommandForArgs(args []string) *cobra.Command {
	return cli.NewRootCommandForArgs(cli.Deps{
		Version:        version,
		Commit:         commit,
		BuiltAt:        builtAt,
		ServiceFactory: newRootService,
	}, args)
}

func newRootService() *app.Service {
	svc := app.NewService()
	if os.Getenv("PINAX_TEST_MODE") != "1" {
		return svc
	}
	raw := strings.TrimSpace(os.Getenv("PINAX_TEST_NOW"))
	if raw == "" {
		return svc
	}
	frozen, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		if day, dayErr := time.Parse("2006-01-02", raw); dayErr == nil {
			frozen = day
		}
	}
	if frozen.IsZero() {
		return svc
	}
	return svc.WithNowFunc(func() time.Time { return frozen.UTC() })
}
