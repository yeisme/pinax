package cloudsync

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/yeisme/pinax/internal/syncwire"
)

const (
	EnvelopeSchemaVersion   = syncwire.EnvelopeSchemaVersion
	HeadSchemaVersion       = "pinax.cloud.head.v1"
	RevisionSchemaVersion   = "pinax.cloud.revision.v1"
	ManifestSchemaVersionV1 = syncwire.ManifestSchemaVersionV1
	ManifestSchemaVersionV2 = syncwire.ManifestSchemaVersionV2
	ManifestSchemaVersion   = syncwire.ManifestSchemaVersion
	ConflictSchemaVersion   = "pinax.cloud.conflict.v1"
)

var (
	ErrRevisionConflict = errors.New("revision_conflict")
	ErrObjectNotFound   = errors.New("object_not_found")
	ErrLockHeld         = errors.New("lock_held")
	ErrInvalidEnvelope  = errors.New("invalid_envelope")
)

// Envelope is the syncwire envelope; cloudsync aliases it so the transport
// layer and the encryption helpers share one wire schema.
type Envelope = syncwire.Envelope

// Manifest wire types are owned by syncwire; aliases keep cloudsync.*
// identifiers working with a single on-wire schema.
type (
	Manifest       = syncwire.Manifest
	ManifestEntry  = syncwire.ManifestEntry
	ManifestDelete = syncwire.ManifestDelete
)

type Head struct {
	SchemaVersion   string `json:"schema_version"`
	VaultID         string `json:"vault_id"`
	CurrentRevision string `json:"current_revision"`
	ManifestBlobID  string `json:"manifest_blob_id"`
	UpdatedAt       string `json:"updated_at"`
	UpdatedByDevice string `json:"updated_by_device"`
}

type Revision struct {
	SchemaVersion    string   `json:"schema_version"`
	RevisionID       string   `json:"revision_id"`
	ParentRevisionID string   `json:"parent_revision_id"`
	ManifestBlobID   string   `json:"manifest_blob_id"`
	BlobIDs          []string `json:"blob_ids"`
	CreatedAt        string   `json:"created_at"`
	CreatedByDevice  string   `json:"created_by_device"`
}

type Conflict struct {
	SchemaVersion    string `json:"schema_version"`
	PathHash         string `json:"path_hash"`
	LocalBlobID      string `json:"local_blob_id"`
	RemoteBlobID     string `json:"remote_blob_id"`
	BaseRevisionID   string `json:"base_revision_id"`
	RemoteRevisionID string `json:"remote_revision_id"`
}

func (c Conflict) Validate() error {
	if c.SchemaVersion != ConflictSchemaVersion || syncwire.IsUnsafePlaintextToken(c.PathHash) || strings.TrimSpace(c.PathHash) == "" || strings.TrimSpace(c.LocalBlobID) == "" || strings.TrimSpace(c.RemoteBlobID) == "" {
		return fmt.Errorf("invalid_conflict")
	}
	return nil
}

type ObjectRef struct {
	PathHash string
	BlobID   string
	BlobHash string
	Size     int64
	Deleted  bool
}

type CommitRequest struct {
	BaseRevision   string
	RevisionID     string
	ManifestBlobID string
	BlobIDs        []string
	ObjectRefs     []ObjectRef
	DeviceID       string
	RequestID      string
}

type CommitResult struct {
	RevisionID     string
	RemoteWrite    bool
	ManifestBlobID string
}

type BlobFact struct {
	BlobID   string
	BlobHash string
	Size     int64
}

type BatchCheckResult struct {
	MissingBlobIDs []string
	Present        []BlobFact
}

type Lock struct {
	DeviceID  string    `json:"device_id"`
	RequestID string    `json:"request_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Layout struct {
	Prefix      string
	WorkspaceID string
	VaultID     string
}

func (l Layout) ProtocolKey() string { return joinKey(l.Prefix, "protocol.json") }
func (l Layout) HeadKey() string     { return joinKey(l.namespace(), "head.json") }
func (l Layout) LockKey() string     { return joinKey(l.namespace(), "locks", "commit.lock") }
func (l Layout) RevisionKey(revisionID string) string {
	return joinKey(l.namespace(), "revisions", safeID(revisionID)+".json")
}
func (l Layout) ManifestKey(blobID string) string {
	return shardedKey(l.namespace(), "manifests", blobID, ".json")
}
func (l Layout) BlobKey(blobID string) string {
	return shardedKey(l.namespace(), "blobs", blobID, ".json")
}

func (l Layout) namespace() string {
	return joinKey(l.Prefix, "workspaces", safeID(l.WorkspaceID), "vaults", safeID(l.VaultID))
}

func shardedKey(prefix, group, id, suffix string) string {
	safe := safeID(id)
	first, second := "00", "00"
	if len(safe) >= 2 {
		first = safe[:2]
	}
	if len(safe) >= 4 {
		second = safe[2:4]
	}
	return joinKey(prefix, group, "sha256", first, second, safe+suffix)
}

func safeID(value string) string {
	value = strings.TrimSpace(value)
	value = strings.ReplaceAll(value, "sha256:", "")
	value = strings.ReplaceAll(value, "blob_", "")
	value = strings.ReplaceAll(value, "manifest_", "")
	value = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.' {
			return r
		}
		return '_'
	}, value)
	if value == "" {
		return "default"
	}
	return value
}

func joinKey(parts ...string) string {
	clean := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.Trim(part, "/")
		if trimmed != "" {
			clean = append(clean, trimmed)
		}
	}
	return path.Join(clean...)
}

type Transport interface {
	CurrentHead(ctx context.Context, vaultID string) (Head, error)
	BatchCheck(ctx context.Context, blobIDs []string) (BatchCheckResult, error)
	PutBlob(ctx context.Context, blobID string, envelope Envelope) error
	GetBlob(ctx context.Context, blobID string) (Envelope, error)
	PutManifest(ctx context.Context, blobID string, envelope Envelope) error
	GetManifest(ctx context.Context, blobID string) (Envelope, error)
	CommitRevision(ctx context.Context, req CommitRequest) (CommitResult, error)
}
