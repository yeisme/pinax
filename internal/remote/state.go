package remote

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yeisme/cli-kit/safeio"
	"go.yaml.in/yaml/v3"
)

const (
	ConfigSchemaVersion  = "pinax.cloud.config.v1"
	SessionSchemaVersion = "pinax.cloud.session.v1"

	CredentialModeDeviceProfile       = "device-profile"
	CredentialModeRepositoryEncrypted = "repository-encrypted"
)

var (
	ErrNotConfigured     = errors.New("cloud not configured")
	ValidCredentialModes = map[string]bool{"": true, CredentialModeDeviceProfile: true, CredentialModeRepositoryEncrypted: true}
)

type LoginRequest struct {
	Endpoint            string
	WorkspaceID         string
	DeviceID            string
	SecretRef           string
	EncryptionSecretRef string
	BackendKind         string
	S3                  *S3Config
	Now                 time.Time
}

type Config struct {
	SchemaVersion       string    `json:"schema_version" yaml:"schema_version"`
	BackendKind         string    `json:"backend_kind,omitempty" yaml:"backend_kind,omitempty"`
	Endpoint            string    `json:"endpoint,omitempty" yaml:"endpoint,omitempty"`
	WorkspaceID         string    `json:"workspace_id" yaml:"workspace_id"`
	DeviceID            string    `json:"device_id" yaml:"device_id"`
	SecretRef           string    `json:"secret_ref,omitempty" yaml:"secret_ref,omitempty"`
	EncryptionSecretRef string    `json:"encryption_secret_ref,omitempty" yaml:"encryption_secret_ref,omitempty"`
	S3                  *S3Config `json:"s3,omitempty" yaml:"s3,omitempty"`
	CreatedAt           string    `json:"created_at" yaml:"created_at"`
	UpdatedAt           string    `json:"updated_at" yaml:"updated_at"`
}

type S3Config struct {
	Bucket          string `json:"bucket" yaml:"bucket"`
	Prefix          string `json:"prefix,omitempty" yaml:"prefix,omitempty"`
	Endpoint        string `json:"endpoint,omitempty" yaml:"endpoint,omitempty"`
	Region          string `json:"region,omitempty" yaml:"region,omitempty"`
	Profile         string `json:"profile,omitempty" yaml:"profile,omitempty"`
	AddressingStyle string `json:"addressing_style,omitempty" yaml:"addressing_style,omitempty"`
	PathStyle       bool   `json:"path_style,omitempty" yaml:"path_style,omitempty"`
	CredentialMode  string `json:"credential_mode,omitempty" yaml:"credential_mode,omitempty"`
}

type DeviceSession struct {
	SchemaVersion string `json:"schema_version"`
	SessionID     string `json:"session_id"`
	DeviceID      string `json:"device_id"`
	Status        string `json:"status"`
	IssuedAt      string `json:"issued_at"`
	UpdatedAt     string `json:"updated_at"`
}

type State struct {
	Config  Config        `json:"config"`
	Session DeviceSession `json:"session"`
}

type DoctorResult struct {
	Configured   bool   `json:"configured"`
	Status       string `json:"status"`
	Code         string `json:"code,omitempty"`
	Message      string `json:"message"`
	BackendKind  string `json:"backend_kind,omitempty"`
	AuthBoundary string `json:"auth_boundary,omitempty"`
	ServerAudit  bool   `json:"server_audit"`
	Endpoint     string `json:"endpoint,omitempty"`
	Workspace    string `json:"workspace_id,omitempty"`
	DeviceID     string `json:"device_id,omitempty"`
}

func Login(root string, req LoginRequest) (State, error) {
	root, err := cleanRoot(root)
	if err != nil {
		return State{}, err
	}
	endpoint := strings.TrimRight(strings.TrimSpace(req.Endpoint), "/")
	workspaceID, deviceID := strings.TrimSpace(req.WorkspaceID), strings.TrimSpace(req.DeviceID)
	s3Cfg := normalizeS3Config(req.S3)
	if endpoint == "" && s3Cfg != nil {
		endpoint = endpointFromS3Config(*s3Cfg)
	}
	if endpoint == "" || workspaceID == "" || deviceID == "" {
		return State{}, fmt.Errorf("cloud endpoint, workspace and device are required")
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return State{}, fmt.Errorf("invalid endpoint URI: %w", err)
	}
	if u.Scheme == "" {
		return State{}, fmt.Errorf("endpoint URI must specify a scheme: %s", endpoint)
	}
	if !IsSupportedScheme(u.Scheme) {
		return State{}, fmt.Errorf("unsupported remote scheme: %s", u.Scheme)
	}
	now := req.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	existing, _ := Load(root)
	createdAt := now.Format(time.RFC3339)
	if existing.Config.CreatedAt != "" {
		createdAt = existing.Config.CreatedAt
	}
	kind := strings.TrimSpace(req.BackendKind)
	if kind == "" {
		kind = backendKindForEndpoint(endpoint)
	}
	cfg := normalizeConfig(Config{
		SchemaVersion: ConfigSchemaVersion, BackendKind: kind, Endpoint: endpoint, WorkspaceID: workspaceID,
		DeviceID: deviceID, SecretRef: strings.TrimSpace(req.SecretRef), EncryptionSecretRef: strings.TrimSpace(req.EncryptionSecretRef),
		S3: s3Cfg, CreatedAt: createdAt, UpdatedAt: now.Format(time.RFC3339),
	})
	sess := DeviceSession{
		SchemaVersion: SessionSchemaVersion, SessionID: sessionID(root, workspaceID, deviceID, now),
		DeviceID: deviceID, Status: "active", IssuedAt: now.Format(time.RFC3339), UpdatedAt: now.Format(time.RFC3339),
	}
	if err := WriteConfig(root, cfg); err != nil {
		return State{}, err
	}
	if err := writeJSON(sessionPath(root), sess, 0o600); err != nil {
		return State{}, err
	}
	return State{Config: cfg, Session: sess}, nil
}

func WriteConfig(root string, config Config) error {
	root, err := cleanRoot(root)
	if err != nil {
		return err
	}
	if err := writeYAML(configPath(root), configForDisk(config), 0o600); err != nil {
		return err
	}
	if err := os.Remove(legacyConfigPath(root)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func Load(root string) (State, error) {
	root, err := cleanRoot(root)
	if err != nil {
		return State{}, err
	}
	var cfg Config
	if err := readYAML(configPath(root), &cfg); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return State{}, err
		}
		if err := readJSON(legacyConfigPath(root), &cfg); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return State{}, ErrNotConfigured
			}
			return State{}, err
		}
	}
	cfg = normalizeConfig(cfg)
	sess := DeviceSession{SchemaVersion: SessionSchemaVersion, DeviceID: cfg.DeviceID, Status: "not_logged_in"}
	if err := readJSON(sessionPath(root), &sess); err != nil && !errors.Is(err, os.ErrNotExist) {
		return State{}, err
	}
	return State{Config: cfg, Session: sess}, nil
}

func Logout(root string) error {
	state, err := Load(root)
	if err != nil {
		return err
	}
	state.Session.Status = "logged_out"
	state.Session.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if state.Session.SchemaVersion == "" {
		state.Session.SchemaVersion = SessionSchemaVersion
	}
	if state.Session.DeviceID == "" {
		state.Session.DeviceID = state.Config.DeviceID
	}
	return writeJSON(sessionPath(root), state.Session, 0o600)
}

func (s State) GetStore(ctx context.Context) (BlobStore, error) {
	return NewStore(ctx, s.Config.Endpoint)
}

func Doctor(root string) DoctorResult {
	state, err := Load(root)
	if err != nil {
		if IsNotConfigured(err) {
			return DoctorResult{Configured: false, Status: "failed", Code: "cloud_not_configured", Message: "cloud backend 尚未配置"}
		}
		return DoctorResult{Configured: false, Status: "failed", Code: "cloud_state_invalid", Message: err.Error()}
	}
	kind := resolvedBackendKind(state.Config)
	authBoundary, serverAudit := backendBoundaryFacts(kind)
	res := DoctorResult{
		Configured: true, Status: "success", Message: "cloud state 可读取", BackendKind: kind,
		AuthBoundary: authBoundary, ServerAudit: serverAudit, Endpoint: state.Config.Endpoint,
		Workspace: state.Config.WorkspaceID, DeviceID: state.Config.DeviceID,
	}
	u, err := url.Parse(state.Config.Endpoint)
	if err != nil {
		res.Status, res.Code, res.Message = "failed", "invalid_endpoint", fmt.Sprintf("invalid endpoint URI: %v", err)
	} else if !IsSupportedScheme(u.Scheme) {
		res.Status, res.Code, res.Message = "failed", "unsupported_scheme", fmt.Sprintf("unsupported remote scheme: %s", u.Scheme)
	}
	return res
}

func IsNotConfigured(err error) bool { return errors.Is(err, ErrNotConfigured) }

func RedactedData(state State) map[string]any {
	secretConfigured := strings.TrimSpace(state.Config.SecretRef) != ""
	return map[string]any{
		"config": map[string]any{
			"schema_version": state.Config.SchemaVersion, "backend_kind": resolvedBackendKind(state.Config),
			"endpoint": state.Config.Endpoint, "workspace_id": state.Config.WorkspaceID, "device_id": state.Config.DeviceID,
			"secret_ref_configured": secretConfigured, "encryption_secret_ref_configured": strings.TrimSpace(EncryptionSecretRef(state.Config)) != "",
			"provider_ref_configured": secretConfigured, "s3": state.Config.S3,
			"created_at": state.Config.CreatedAt, "updated_at": state.Config.UpdatedAt,
		},
		"session": state.Session,
	}
}

func resolvedBackendKind(cfg Config) string {
	if strings.TrimSpace(cfg.BackendKind) != "" {
		return cfg.BackendKind
	}
	return backendKindForEndpoint(cfg.Endpoint)
}

func backendBoundaryFacts(kind string) (string, bool) {
	if kind == "server" {
		return "pinax_cloud_server", true
	}
	return "provider_credentials", false
}

func backendKindForEndpoint(endpoint string) string {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return "unknown"
	}
	switch s := strings.ToLower(u.Scheme); s {
	case "http", "https":
		return "server"
	case "s3":
		return "s3-direct"
	case "rclone":
		return "rclone-direct"
	case "file":
		return "embedded"
	default:
		return s
	}
}

func cleanRoot(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		root = "."
	}
	return filepath.Abs(root)
}

func configPath(root string) string { return filepath.Join(root, ".pinax", "cloud", "config.yaml") }
func legacyConfigPath(root string) string {
	return filepath.Join(root, ".pinax", "cloud", "config.json")
}
func sessionPath(root string) string { return filepath.Join(root, ".pinax", "cloud", "session.json") }

func normalizeConfig(c Config) Config {
	if c.SchemaVersion == "" {
		c.SchemaVersion = ConfigSchemaVersion
	}
	c.Endpoint = strings.TrimRight(strings.TrimSpace(c.Endpoint), "/")
	c.WorkspaceID, c.DeviceID = strings.TrimSpace(c.WorkspaceID), strings.TrimSpace(c.DeviceID)
	c.SecretRef, c.EncryptionSecretRef = strings.TrimSpace(c.SecretRef), strings.TrimSpace(c.EncryptionSecretRef)
	c.BackendKind = strings.TrimSpace(c.BackendKind)
	c.S3 = normalizeS3Config(c.S3)
	if c.S3 == nil && backendKindForEndpoint(c.Endpoint) == "s3-direct" {
		c.S3 = s3ConfigFromEndpoint(c.Endpoint)
	}
	if c.Endpoint == "" && c.S3 != nil {
		c.Endpoint = endpointFromS3Config(*c.S3)
	}
	if c.BackendKind == "" {
		c.BackendKind = backendKindForEndpoint(c.Endpoint)
	}
	return c
}

func EncryptionSecretRef(c Config) string {
	if ref := strings.TrimSpace(c.EncryptionSecretRef); ref != "" {
		return ref
	}
	return strings.TrimSpace(c.SecretRef)
}

func configForDisk(c Config) Config {
	c = normalizeConfig(c)
	if resolvedBackendKind(c) == "s3-direct" && c.S3 != nil {
		c.Endpoint = ""
	}
	return c
}

func normalizeS3Config(cfg *S3Config) *S3Config {
	if cfg == nil {
		return nil
	}
	n := *cfg
	n.Bucket = strings.TrimSpace(n.Bucket)
	if n.Bucket == "" {
		return nil
	}
	if n.Prefix = strings.Trim(strings.TrimSpace(n.Prefix), "/"); n.Prefix != "" {
		n.Prefix += "/"
	}
	n.Endpoint = strings.TrimRight(strings.TrimSpace(n.Endpoint), "/")
	n.Region, n.Profile = strings.TrimSpace(n.Region), strings.TrimSpace(n.Profile)
	n.AddressingStyle = normalizeS3AddressingStyle(n.AddressingStyle)
	if n.CredentialMode = strings.TrimSpace(n.CredentialMode); n.CredentialMode == "" {
		n.CredentialMode = CredentialModeDeviceProfile
	}
	switch n.AddressingStyle {
	case "path":
		n.PathStyle = true
	case "virtual-hosted":
		n.PathStyle = false
	default:
		n.PathStyle = n.PathStyle || defaultS3PathStyle(n.Endpoint)
	}
	return &n
}

func normalizeS3AddressingStyle(style string) string {
	switch s := strings.ToLower(strings.TrimSpace(style)); s {
	case "path", "path-style", "path_style", "on", "true":
		return "path"
	case "virtual", "virtual-hosted", "virtual_hosted", "host", "hosted":
		return "virtual-hosted"
	case "auto", "":
		return ""
	default:
		return s
	}
}

func endpointFromS3Config(c S3Config) string {
	ep := "s3://" + strings.TrimSpace(c.Bucket)
	if p := strings.Trim(strings.TrimSpace(c.Prefix), "/"); p != "" {
		ep += "/" + p
	}
	v := url.Values{}
	if u := strings.TrimRight(strings.TrimSpace(c.Endpoint), "/"); u != "" {
		v.Set("endpoint", u)
	}
	if s := normalizeS3AddressingStyle(c.AddressingStyle); s != "" {
		v.Set("addressing_style", s)
	}
	if c.PathStyle {
		v.Set("path_style", "true")
	}
	if r := strings.TrimSpace(c.Region); r != "" {
		v.Set("region", r)
	}
	if p := strings.TrimSpace(c.Profile); p != "" {
		v.Set("profile", p)
	}
	if q := v.Encode(); q != "" {
		ep += "?" + q
	}
	return ep
}

func s3ConfigFromEndpoint(endpoint string) *S3Config {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || strings.ToLower(u.Scheme) != "s3" || strings.TrimSpace(u.Host) == "" {
		return nil
	}
	q := u.Query()
	return normalizeS3Config(&S3Config{
		Bucket: u.Host, Prefix: strings.TrimPrefix(u.Path, "/"),
		Endpoint: strings.TrimSpace(q.Get("endpoint")), Region: strings.TrimSpace(q.Get("region")),
		Profile:         strings.TrimSpace(q.Get("profile")),
		AddressingStyle: normalizeS3AddressingStyle(firstNonEmpty(q.Get("addressing_style"), q.Get("path"))),
		PathStyle:       strings.EqualFold(q.Get("path_style"), "true"),
	})
}

func readYAML(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return yaml.Unmarshal(b, v)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeYAML(path string, v any, perm os.FileMode) error {
	return safeio.WriteYAMLAtomic(path, v, perm)
}

func writeJSON(path string, v any, perm os.FileMode) error {
	return safeio.WriteJSONAtomic(path, v, perm)
}

func sessionID(root, workspaceID, deviceID string, now time.Time) string {
	h := sha1.Sum([]byte(root + "\x00" + workspaceID + "\x00" + deviceID + "\x00" + now.Format(time.RFC3339Nano)))
	return "cloud_sess_" + hex.EncodeToString(h[:])[:20]
}
