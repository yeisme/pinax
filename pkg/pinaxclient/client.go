package pinaxclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
)

const (
	defaultTimeout          = 15 * time.Second
	maxClientTimeout        = 2 * time.Minute
	defaultMaxRequestBytes  = int64(1 << 20)
	defaultMaxResponseBytes = int64(4 << 20)
	maxConfiguredBodyBytes  = int64(64 << 20)
)

var operationIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func NewMutationIdentity() (MutationIdentity, error) {
	op, err := randomOpaque("op_")
	if err != nil {
		return MutationIdentity{}, newError(CodeInvalidConfig, "Pinax operation identity could not be generated", err)
	}
	idem, err := randomOpaque("idem_")
	if err != nil {
		return MutationIdentity{}, newError(CodeInvalidConfig, "Pinax idempotency identity could not be generated", err)
	}
	return MutationIdentity{OperationID: op, IdempotencyKey: idem}, nil
}

func randomOpaque(prefix string) (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

type Config struct {
	BaseURL, Token, TokenFile         string
	HTTPClient                        *http.Client
	Timeout                           time.Duration
	MaxRequestBytes, MaxResponseBytes int64
}

type Client struct {
	baseURL                           *url.URL
	token                             string
	http                              *http.Client
	maxRequestBytes, maxResponseBytes int64
}

func New(cfg Config) (*Client, error) {
	baseURL, err := validateBaseURL(cfg.BaseURL)
	if err != nil {
		return nil, newError(CodeInvalidConfig, "Pinax base URL is invalid", err)
	}
	if cfg.Token != "" && cfg.TokenFile != "" {
		return nil, newError(CodeInvalidConfig, "Pinax bearer token sources conflict", nil)
	}
	token := cfg.Token
	if cfg.TokenFile != "" {
		if token, err = LoadTokenFile(cfg.TokenFile); err != nil {
			return nil, err
		}
	}
	if strings.ContainsAny(token, "\r\n") {
		return nil, newError(CodeInvalidConfig, "Pinax bearer token contains invalid control characters", nil)
	}
	if cfg.Timeout < 0 || cfg.Timeout > maxClientTimeout {
		return nil, newError(CodeInvalidConfig, "Pinax client timeout is invalid", nil)
	}
	maxReq, err := boundedSize(cfg.MaxRequestBytes, defaultMaxRequestBytes)
	if err != nil {
		return nil, newError(CodeInvalidConfig, "Pinax request size limit is invalid", err)
	}
	maxResp, err := boundedSize(cfg.MaxResponseBytes, defaultMaxResponseBytes)
	if err != nil {
		return nil, newError(CodeInvalidConfig, "Pinax response size limit is invalid", err)
	}
	hc := &http.Client{}
	if cfg.HTTPClient != nil {
		*hc = *cfg.HTTPClient
	}
	if cfg.Timeout > 0 {
		hc.Timeout = cfg.Timeout
	} else if hc.Timeout <= 0 {
		hc.Timeout = defaultTimeout
	}
	if hc.Timeout > maxClientTimeout {
		return nil, newError(CodeInvalidConfig, "Pinax client timeout is invalid", nil)
	}
	hc.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{baseURL, token, hc, maxReq, maxResp}, nil
}

func (c *Client) Ping(ctx context.Context) (Projection, error) { return c.getProjection(ctx, "/") }
func (c *Client) Capabilities(ctx context.Context) (Projection, error) {
	return c.getProjection(ctx, "/v1/capabilities")
}

func (c *Client) Manifest(ctx context.Context) (Manifest, error) {
	m, err := getField[Manifest](c, ctx, "/v1/manifest", nil, "manifest")
	if err != nil {
		return Manifest{}, err
	}
	if m.SchemaVersion != TransportManifestSchemaV1 || !validSHA256Digest(m.Digest) {
		return Manifest{}, newError(CodeUpstreamInvalidResponse, "Pinax manifest identity is invalid", nil)
	}
	for _, cap := range m.Capabilities {
		if (cap.ExecutionLocation != "" && !validExecLoc(cap.ExecutionLocation)) ||
			(cap.WriteStrategy != "" && !validWriteStrategy(cap.WriteStrategy)) ||
			(cap.OwnerAction != nil && !validExecLoc(cap.OwnerAction.ExecutionLocation)) {
			return Manifest{}, newError(CodeUpstreamInvalidResponse, "Pinax manifest metadata is invalid", nil)
		}
		for _, b := range cap.Bindings {
			if b.ExecutionLocation != "" && !validExecLoc(b.ExecutionLocation) {
				return Manifest{}, newError(CodeUpstreamInvalidResponse, "Pinax manifest binding execution location is invalid", nil)
			}
		}
	}
	return m, nil
}

func validExecLoc(v string) bool {
	return v == "vault_owner" || v == "remote_service" || v == "client_local"
}
func validWriteStrategy(v string) bool {
	return v == "readonly" || v == "dry_run_then_apply" || v == "proposal_then_apply" || v == "snapshot_then_apply"
}

func (c *Client) Readiness(ctx context.Context) (ConnectionReadiness, error) {
	r, err := getField[ConnectionReadiness](c, ctx, "/v1/readiness", nil, "readiness")
	if err != nil {
		return ConnectionReadiness{}, err
	}
	if r.SchemaVersion != ConnectionReadinessSchemaV1 || !validReadiness(r.Overall) {
		return ConnectionReadiness{}, newError(CodeUpstreamInvalidResponse, "Pinax readiness identity is invalid", nil)
	}
	for _, name := range requiredReadinessLayers {
		if layer, ok := r.Layers[name]; !ok || !validReadiness(layer) {
			return ConnectionReadiness{}, newError(CodeUpstreamInvalidResponse, "Pinax readiness layers are invalid", nil)
		}
	}
	for _, layer := range r.Layers {
		if !validReadiness(layer) {
			return ConnectionReadiness{}, newError(CodeUpstreamInvalidResponse, "Pinax readiness layer is invalid", nil)
		}
	}
	return r, nil
}

func (c *Client) Operation(ctx context.Context, opID string) (Operation, error) {
	if !operationIDPattern.MatchString(opID) {
		return Operation{}, newError(CodeRequestInvalid, "Pinax operation ID is invalid", nil)
	}
	p, err := c.getProjection(ctx, "/v1/operations/"+url.PathEscape(opID))
	if err != nil {
		return Operation{}, err
	}
	return decodeOperationProjection(p, opID)
}
func (c *Client) OperationGet(ctx context.Context, opID string) (Operation, error) {
	return c.Operation(ctx, opID)
}

func (c *Client) ReconcileOperation(ctx context.Context, opID string) (Operation, error) {
	if !operationIDPattern.MatchString(opID) {
		return Operation{}, newError(CodeRequestInvalid, "Pinax operation ID is invalid", nil)
	}
	p, err := c.doProjection(ctx, http.MethodPost, "/v1/operations/"+url.PathEscape(opID)+":reconcile", nil, nil, "", nil)
	if err != nil {
		return Operation{}, withOperationReconcile(err, opID)
	}
	return decodeOperationProjection(p, opID)
}
func (c *Client) OperationReconcile(ctx context.Context, opID string) (Operation, error) {
	return c.ReconcileOperation(ctx, opID)
}

func decodeOperationProjection(p Projection, opID string) (Operation, error) {
	op, err := decodeField[Operation](p, "operation")
	if err != nil {
		return Operation{}, withOperationReconcile(err, opID)
	}
	if op.SchemaVersion != OperationSchemaV1 || op.OperationID != opID || op.CapabilityID == "" || op.BindingID == "" || !validOperationStatus(op.Status) || op.CreatedAt == "" || op.UpdatedAt == "" || op.AcceptedAt == "" {
		return Operation{}, &Error{Code: CodeUpstreamInvalidResponse, Message: "Pinax operation identity is invalid", OperationRef: opID, ReconcileRequired: true}
	}
	if (op.Status == "applying" || op.Status == "reconcile_required") && !op.ReconcileRequired {
		return Operation{}, &Error{Code: CodeUpstreamInvalidResponse, Message: "Pinax operation recovery facts are invalid", OperationRef: opID, ReconcileRequired: true}
	}
	return op, nil
}

func (c *Client) CallRPC(ctx context.Context, req RPCRequest) (Projection, error) {
	if strings.TrimSpace(req.Method) == "" {
		return Projection{}, newError(CodeRequestInvalid, "Pinax RPC method is required", nil)
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return Projection{}, newError(CodeRequestInvalid, "Pinax RPC request could not be encoded", err)
	}
	if int64(len(payload)) > c.maxRequestBytes {
		return Projection{}, newError(CodeRequestInvalid, "Pinax RPC request exceeds the configured size limit", nil)
	}
	return c.doProjection(ctx, http.MethodPost, "/v1/rpc", nil, bytes.NewReader(payload), "application/json", nil)
}

func (c *Client) CallMutationRPC(ctx context.Context, req RPCRequest, id MutationIdentity) (Projection, error) {
	if !operationIDPattern.MatchString(id.OperationID) || !operationIDPattern.MatchString(id.IdempotencyKey) {
		return Projection{}, newError(CodeRequestInvalid, "Pinax mutation identity is invalid", nil)
	}
	opID, _ := req.Params["operation_id"].(string)
	idemKey, _ := req.Params["idempotency_key"].(string)
	if opID != id.OperationID || idemKey != id.IdempotencyKey {
		return Projection{}, newError(CodeRequestInvalid, "Pinax mutation request identity does not match the retained binding", nil)
	}
	return c.callMutationRPC(ctx, req, id, true)
}

func (c *Client) callMutationRPC(ctx context.Context, req RPCRequest, id MutationIdentity, allowRetry bool) (Projection, error) {
	p, err := c.CallRPC(ctx, req)
	if err == nil || !ambiguousMutationError(err) {
		return p, err
	}
	op, recErr := c.Operation(ctx, id.OperationID)
	if recErr != nil {
		return Projection{}, mutationOutcomeUnknown(id.OperationID, err, recErr)
	}
	if op.Status == "accepted" || op.Status == "applying" || op.Status == "reconcile_required" {
		if op, recErr = c.ReconcileOperation(ctx, id.OperationID); recErr != nil {
			return Projection{}, mutationOutcomeUnknown(id.OperationID, err, recErr)
		}
	}
	if op.Status == "succeeded" {
		return mutationProjectionFromOperation(op, true), nil
	}
	if op.Status == "failed" && op.Retryable && op.ReplaySafe && allowRetry {
		return c.callMutationRPC(ctx, req, id, false)
	}
	return mutationProjectionError(op)
}

func ambiguousMutationError(err error) bool {
	var ce *Error
	return errors.As(err, &ce) && (ce.Code == CodeRequestFailed || ce.HTTPStatus >= 500 ||
		(ce.HTTPStatus >= 200 && ce.HTTPStatus < 300 && (ce.Code == CodeUpstreamInvalidResponse || ce.Code == CodeResponseTooLarge)))
}

func mutationOutcomeUnknown(opID string, aErr, rErr error) error {
	return &Error{
		Code: CodeMutationOutcomeUnknown, Message: "Pinax mutation outcome could not be proven",
		RequiredAction: "Run pinax operation reconcile " + opID + " --json; do not repeat the mutation",
		OperationRef:   opID, ReconcileRequired: true, cause: errors.Join(aErr, rErr),
	}
}

func mutationProjectionFromOperation(op Operation, recovered bool) Projection {
	facts := map[string]string{
		"operation_id": op.OperationID, "operation_status": op.Status,
		"retryable": strconv.FormatBool(op.Retryable), "replay_safe": strconv.FormatBool(op.ReplaySafe),
		"reconcile_required": strconv.FormatBool(op.ReconcileRequired),
		"idempotent_replay":  strconv.FormatBool(recovered), "recovered_from_operation": strconv.FormatBool(recovered),
	}
	for k, v := range map[string]string{"receipt_ref": op.ReceiptRef, "resource_ref": op.ResourceRef, "revision_before": op.RevisionBefore, "revision_after": op.RevisionAfter} {
		if v != "" {
			facts[k] = v
		}
	}
	var res map[string]any
	if len(op.Result) > 0 && json.Unmarshal(op.Result, &res) == nil {
		for k, v := range res {
			if s, ok := v.(string); ok && s != "" {
				if _, reserved := facts[k]; !reserved {
					facts[k] = s
				}
			}
		}
	}
	data, _ := json.Marshal(map[string]any{"operation": op})
	return Projection{SpecVersion: ProjectionSpecVersion, Command: op.CapabilityID, Status: "success", Summary: "Remote mutation was recovered from its durable operation.", Facts: facts, Data: data}
}

func mutationProjectionError(op Operation) (Projection, error) {
	p := mutationProjectionFromOperation(op, true)
	code, msg, reconcile := CodeReconcileRequired, "Pinax mutation requires operation reconciliation", true
	if op.Status == "failed" {
		code, msg, reconcile = "operation_failed", "Pinax mutation failed and is not safe to replay automatically", false
		if op.Error != nil {
			if op.Error.Code != "" {
				code = op.Error.Code
			}
			if op.Error.Message != "" {
				msg = op.Error.Message
			}
		}
	}
	action := "Run pinax operation reconcile " + op.OperationID + " --json; do not repeat the mutation"
	p.Status, p.Error = "failed", &CommandError{Code: code, Message: msg, Hint: action}
	return p, &Error{Code: code, Message: msg, Retryable: op.Retryable, RequiredAction: action, OperationRef: op.OperationID, ReconcileRequired: reconcile}
}

type InboxCaptureRequest struct {
	Title, Body, Slug, OperationID, IdempotencyKey string
	Tags                                           []string
	DryRun, Yes                                    bool
}

func (c *Client) InboxCapture(ctx context.Context, r InboxCaptureRequest, id MutationIdentity) (Projection, error) {
	if strings.TrimSpace(r.Title) == "" {
		return Projection{}, newError(CodeRequestInvalid, "Pinax inbox capture requires a title", nil)
	}
	if err := checkBoundIdentity(r.OperationID, r.IdempotencyKey, id, "inbox capture"); err != nil {
		return Projection{}, err
	}
	return c.CallMutationRPC(ctx, RPCRequest{"Pinax.Inbox.Capture", map[string]any{"title": r.Title, "body": r.Body, "tags": r.Tags, "slug": r.Slug, "dry_run": r.DryRun, "yes": r.Yes, "operation_id": id.OperationID, "idempotency_key": id.IdempotencyKey}}, id)
}

type FolderRenameRequest struct {
	Path, TargetPath, ExpectedRevision, OperationID, IdempotencyKey string
	DryRun, Yes                                                     bool
}

func (c *Client) FolderRename(ctx context.Context, r FolderRenameRequest, id MutationIdentity) (Projection, error) {
	if strings.TrimSpace(r.Path) == "" || strings.TrimSpace(r.TargetPath) == "" {
		return Projection{}, newError(CodeRequestInvalid, "Pinax folder rename requires source and target paths", nil)
	}
	if err := checkBoundIdentity(r.OperationID, r.IdempotencyKey, id, "folder rename"); err != nil {
		return Projection{}, err
	}
	return c.CallMutationRPC(ctx, RPCRequest{"Pinax.Folder.Rename", map[string]any{"path": r.Path, "target_path": r.TargetPath, "expected_revision": r.ExpectedRevision, "dry_run": r.DryRun, "yes": r.Yes, "operation_id": id.OperationID, "idempotency_key": id.IdempotencyKey}}, id)
}

func checkBoundIdentity(opID, idemKey string, id MutationIdentity, label string) error {
	if (opID != "" && opID != id.OperationID) || (idemKey != "" && idemKey != id.IdempotencyKey) {
		return newError(CodeRequestInvalid, "Pinax "+label+" identity does not match the retained binding", nil)
	}
	return nil
}

type SyncRequest struct {
	Identity                             MutationIdentity
	Target, BaseRevision, RemoteRevision string
	Yes, DryRun, ContentDiff             bool
}
type SyncConflictRequest struct {
	Identity                   MutationIdentity
	File, MergedPath           string
	KeepLocal, KeepRemote, Yes bool
}

func syncTarget(t string) string {
	if t == "" {
		return "capsa"
	}
	return t
}
func (c *Client) SyncStatus(ctx context.Context) (Projection, error) {
	return c.CallRPC(ctx, RPCRequest{Method: "Pinax.Sync.Status"})
}
func (c *Client) SyncDiff(ctx context.Context, r SyncRequest) (Projection, error) {
	return c.CallRPC(ctx, RPCRequest{"Pinax.Sync.Diff", map[string]any{"target": syncTarget(r.Target), "base_revision": r.BaseRevision, "remote_revision": r.RemoteRevision, "content_diff": r.ContentDiff}})
}
func (c *Client) SyncPush(ctx context.Context, r SyncRequest) (Projection, error) {
	return c.callSyncMutation(ctx, r.Identity, "Pinax.Sync.Push", map[string]any{"target": syncTarget(r.Target), "yes": r.Yes, "dry_run": r.DryRun, "base_revision": r.BaseRevision, "remote_revision": r.RemoteRevision})
}
func (c *Client) SyncPull(ctx context.Context, r SyncRequest) (Projection, error) {
	return c.callSyncMutation(ctx, r.Identity, "Pinax.Sync.Pull", map[string]any{"target": syncTarget(r.Target), "yes": r.Yes, "dry_run": r.DryRun, "base_revision": r.BaseRevision, "remote_revision": r.RemoteRevision})
}
func (c *Client) SyncConflictsList(ctx context.Context) (Projection, error) {
	return c.CallRPC(ctx, RPCRequest{Method: "Pinax.Sync.Conflicts.List"})
}
func (c *Client) SyncConflictsDiff(ctx context.Context, file string) (Projection, error) {
	return c.CallRPC(ctx, RPCRequest{"Pinax.Sync.Conflicts.Diff", map[string]any{"file": file}})
}
func (c *Client) SyncConflictsResolve(ctx context.Context, r SyncConflictRequest) (Projection, error) {
	return c.callSyncMutation(ctx, r.Identity, "Pinax.Sync.Conflicts.Resolve", map[string]any{"file": r.File, "keep_local": r.KeepLocal, "keep_remote": r.KeepRemote, "merged_path": r.MergedPath, "yes": r.Yes})
}
func (c *Client) callSyncMutation(ctx context.Context, id MutationIdentity, method string, params map[string]any) (Projection, error) {
	req := RPCRequest{method, params}
	if id.OperationID == "" && id.IdempotencyKey == "" {
		return c.CallRPC(ctx, req)
	}
	params["operation_id"], params["idempotency_key"] = id.OperationID, id.IdempotencyKey
	return c.CallMutationRPC(ctx, req, id)
}

// Generic HTTP/JSON/Projection helpers.

func getField[T any](c *Client, ctx context.Context, endpointPath string, q url.Values, key string) (T, error) {
	var zero T
	p, err := c.doProjection(ctx, http.MethodGet, endpointPath, q, nil, "", nil)
	if err != nil {
		return zero, err
	}
	return decodeField[T](p, key)
}

func decodeField[T any](p Projection, key string) (T, error) {
	var zero T
	var env map[string]json.RawMessage
	if err := decodeProjectionData(p, &env); err != nil {
		return zero, err
	}
	raw, ok := env[key]
	if !ok || len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return zero, newError(CodeUpstreamInvalidResponse, "Pinax owner projection data is invalid", nil)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return zero, newError(CodeUpstreamInvalidResponse, "Pinax owner projection data is invalid", err)
	}
	return out, nil
}

func (c *Client) getProjection(ctx context.Context, p string) (Projection, error) {
	return c.doProjection(ctx, http.MethodGet, p, nil, nil, "", nil)
}
func (c *Client) getReaderProjection(ctx context.Context, p string, q url.Values) (Projection, error) {
	return c.doProjection(ctx, http.MethodGet, p, q, nil, "", nil)
}

func (c *Client) doProjection(ctx context.Context, method, epPath string, query url.Values, body io.Reader, ct string, headers map[string]string) (Projection, error) {
	resp, encoded, err := c.doRaw(ctx, method, epPath, query, body, ct, headers)
	if err != nil {
		return Projection{}, err
	}
	var p Projection
	if err := json.Unmarshal(encoded, &p); err != nil || p.SpecVersion != ProjectionSpecVersion || p.Command == "" || p.Status == "" {
		return Projection{}, &Error{Code: CodeUpstreamInvalidResponse, Message: "Pinax owner returned an invalid projection", HTTPStatus: resp.StatusCode, RequestID: resp.Header.Get("X-Request-ID")}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || p.Error != nil || p.Status == "failed" {
		return p, projectionClientError(p, resp)
	}
	return p, nil
}

func (c *Client) doRaw(ctx context.Context, method, epPath string, query url.Values, body io.Reader, ct string, headers map[string]string) (*http.Response, []byte, error) {
	ep, err := c.endpoint(epPath)
	if err != nil {
		return nil, nil, newError(CodeRequestInvalid, "Pinax request path is invalid", err)
	}
	if len(query) > 0 {
		ep.RawQuery = query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, ep.String(), body)
	if err != nil {
		return nil, nil, newError(CodeRequestInvalid, "Pinax request could not be created", err)
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		ce := newError(CodeRequestFailed, "Pinax owner request failed", err)
		ce.Retryable = true
		return nil, nil, ce
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, nil, &Error{Code: CodeRedirectRejected, Message: "Pinax owner redirect was rejected", HTTPStatus: resp.StatusCode, RequestID: resp.Header.Get("X-Request-ID")}
	}
	encoded, err := io.ReadAll(io.LimitReader(resp.Body, c.maxResponseBytes+1))
	if err != nil {
		return nil, nil, newError(CodeRequestFailed, "Pinax owner response could not be read", err)
	}
	if int64(len(encoded)) > c.maxResponseBytes {
		return nil, nil, &Error{Code: CodeResponseTooLarge, Message: "Pinax owner response exceeds the configured size limit", HTTPStatus: resp.StatusCode, RequestID: resp.Header.Get("X-Request-ID")}
	}
	return resp, encoded, nil
}

func (c *Client) endpoint(epPath string) (*url.URL, error) {
	if c == nil || c.baseURL == nil {
		return nil, fmt.Errorf("client is not configured")
	}
	if !strings.HasPrefix(epPath, "/") || strings.ContainsAny(epPath, "?#") {
		return nil, fmt.Errorf("endpoint path must be absolute and query-free")
	}
	ep := *c.baseURL
	ep.Path, ep.RawPath, ep.RawQuery, ep.Fragment = strings.TrimSuffix(ep.Path, "/")+epPath, "", "", ""
	return &ep, nil
}

func validateBaseURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.Opaque != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("base URL is invalid")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("base URL scheme must be http or https")
	}
	if parsed.Scheme == "http" && !isLoopbackHost(parsed.Hostname()) {
		return nil, fmt.Errorf("plain HTTP is allowed only for loopback hosts")
	}
	decoded, err := url.PathUnescape(parsed.EscapedPath())
	if err != nil || strings.Contains(decoded, "\x00") {
		return nil, fmt.Errorf("base URL path is invalid")
	}
	for _, seg := range strings.Split(decoded, "/") {
		if seg == ".." || seg == "." {
			return nil, fmt.Errorf("base URL path traversal is not allowed")
		}
	}
	if cleaned := path.Clean("/" + strings.TrimPrefix(decoded, "/")); cleaned == "/" {
		parsed.Path = ""
	} else {
		parsed.Path = strings.TrimSuffix(cleaned, "/")
	}
	parsed.RawPath = ""
	return parsed, nil
}

func isLoopbackHost(host string) bool {
	norm := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	ip := net.ParseIP(norm)
	return norm == "localhost" || (ip != nil && ip.IsLoopback())
}

func boundedSize(configured, fallback int64) (int64, error) {
	if configured == 0 {
		return fallback, nil
	}
	if configured < 0 || configured > maxConfiguredBodyBytes {
		return 0, fmt.Errorf("size must be between 1 and %d bytes", maxConfiguredBodyBytes)
	}
	return configured, nil
}

func decodeProjectionData(p Projection, target any) error {
	if len(p.Data) == 0 || bytes.Equal(bytes.TrimSpace(p.Data), []byte("null")) {
		return newError(CodeUpstreamInvalidResponse, "Pinax owner projection has no typed data", nil)
	}
	if err := json.Unmarshal(p.Data, target); err != nil {
		return newError(CodeUpstreamInvalidResponse, "Pinax owner projection data is invalid", err)
	}
	return nil
}

func decodeValidatedProjection(p Projection, schemaID string, target any) error {
	var raw any
	if json.Unmarshal(p.Data, &raw) != nil || catalogschema.ValidatePayload(catalogschema.Default(), schemaID, raw) != nil {
		return newError(CodeUpstreamInvalidResponse, "Pinax owner response violated its schema", nil)
	}
	return decodeProjectionData(p, target)
}

func validateJSONPayload(value any, schemaID string, maxBytes int64) (map[string]any, error) {
	wire, err := json.Marshal(value)
	if err != nil || int64(len(wire)) > maxBytes {
		return nil, newError(CodeRequestInvalid, "Pinax request exceeds its JSON transport budget", nil)
	}
	var payload map[string]any
	if json.Unmarshal(wire, &payload) != nil || catalogschema.ValidatePayload(catalogschema.Default(), schemaID, payload) != nil {
		return nil, newError(CodeRequestInvalid, "Pinax request violated its schema", nil)
	}
	return payload, nil
}

func projectionClientError(p Projection, resp *http.Response) *Error {
	ce := &Error{
		Code: CodeRequestFailed, Message: "Pinax owner request failed",
		HTTPStatus: resp.StatusCode, Retryable: resp.StatusCode == 429 || resp.StatusCode == 502 || resp.StatusCode == 503 || resp.StatusCode == 504,
		RequestID: resp.Header.Get("X-Request-ID"),
	}
	if p.Error != nil {
		if p.Error.Code != "" {
			ce.Code = p.Error.Code
		}
		if p.Error.Message != "" {
			ce.Message = p.Error.Message
		}
		ce.RequiredAction = p.Error.Hint
	}
	if len(p.Facts) > 0 {
		ce.Facts = p.Facts
	}
	if len(p.Actions) > 0 {
		ce.Actions = p.Actions
	}
	return ce
}

func withOperationReconcile(err error, opID string) error {
	var ce *Error
	if errors.As(err, &ce) {
		cp := *ce
		cp.OperationRef, cp.ReconcileRequired = opID, true
		return &cp
	}
	return &Error{Code: CodeUpstreamInvalidResponse, Message: "Pinax operation response is invalid", OperationRef: opID, ReconcileRequired: true, cause: err}
}

func validSHA256Digest(v string) bool {
	if len(v) != 71 || !strings.HasPrefix(v, "sha256:") {
		return false
	}
	for _, ch := range v[7:] {
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}

func validReadiness(v Readiness) bool {
	return strings.TrimSpace(v.Status) != "" && (v.Maturity == "exploratory" || v.Maturity == "first-support" || v.Maturity == "mature")
}
func validOperationStatus(s string) bool {
	return s == "accepted" || s == "applying" || s == "succeeded" || s == "failed" || s == "reconcile_required"
}
func validTimestamps(req, opt []string) bool {
	for _, s := range req {
		if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
			return false
		}
	}
	for _, s := range opt {
		if s != "" {
			if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
				return false
			}
		}
	}
	return true
}
func validObjectID(id string) bool {
	return strings.TrimSpace(id) != "" && !strings.ContainsAny(id, "/\\?#\x00") && utf8.ValidString(id)
}
func validUTF8Body(body string) bool {
	return len(body) <= catalogschema.WriterMaxBodyBytes && utf8.ValidString(body) && !strings.ContainsRune(body, 0)
}
func validRelMDPath(p string) bool {
	if path.IsAbs(p) || path.Clean(p) != p || strings.ContainsAny(p, "\\:\x00{}") || !strings.EqualFold(path.Ext(p), ".md") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}
