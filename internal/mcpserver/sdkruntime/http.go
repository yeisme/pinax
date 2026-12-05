package sdkruntime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/mcpserver"
)

var prehandledHTTPNotifications = map[string]struct{}{
	"notifications/roots/list_changed": {},
	"notifications/initialized":        {},
	"notifications/cancelled":          {},
}

// NewStreamableHTTPHandler builds a stateless JSON-response Streamable HTTP MCP
// handler backed by the official Go SDK runtime. Valid JSON-RPC notifications
// (notifications/roots/list_changed, notifications/initialized,
// notifications/cancelled) are pre-handled with HTTP 202 Accepted even when
// Accept omits text/event-stream.
func NewStreamableHTTPHandler(service *app.Service, vault string, options mcpserver.ServerOptions) http.Handler {
	server := New(service, vault, options)
	sdkHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		DisableLocalhostProtection: true,
		Logger:                     slog.New(slog.DiscardHandler),
	})
	return wrapNotificationPrehandler(sdkHandler, mcp.DefaultMaxRequestBodyBytes)
}

func wrapNotificationPrehandler(next http.Handler, maxBytes int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Body == nil {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				http.Error(w, fmt.Sprintf("request body exceeds %d bytes", mbe.Limit), http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		if int64(len(body)) > maxBytes {
			http.Error(w, fmt.Sprintf("request body exceeds %d bytes", maxBytes), http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if isPrehandledNotificationPayload(body) {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isPrehandledNotificationPayload(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return false
	}
	if trimmed[0] == '[' {
		var batch []json.RawMessage
		if json.Unmarshal(trimmed, &batch) != nil || len(batch) == 0 {
			return false
		}
		for _, item := range batch {
			if !isPrehandledNotificationObject(item) {
				return false
			}
		}
		return true
	}
	return isPrehandledNotificationObject(trimmed)
}

func isPrehandledNotificationObject(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(trimmed, &fields) != nil {
		return false
	}
	if _, hasID := fields["id"]; hasID {
		return false
	}
	var version string
	if json.Unmarshal(fields["jsonrpc"], &version) != nil || version != "2.0" {
		return false
	}
	var method string
	if json.Unmarshal(fields["method"], &method) != nil {
		return false
	}
	if _, ok := prehandledHTTPNotifications[method]; !ok {
		return false
	}
	if paramsRaw, hasParams := fields["params"]; hasParams {
		pTrimmed := bytes.TrimSpace(paramsRaw)
		if len(pTrimmed) > 0 && pTrimmed[0] != '{' && string(pTrimmed) != "null" {
			return false
		}
	}
	return true
}
