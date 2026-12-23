package promptasset

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/yeisme/pinax/internal/index/model"
	"github.com/yeisme/pinax/internal/sqlitedsn"
	"go.yaml.in/yaml/v3"
	"gorm.io/gorm"
)

const SchemaVersion = "yeisme.prompt_asset.v1"

var (
	allowedLifecycles  = map[string]bool{"draft": true, "tested": true, "accepted": true, "promoted": true, "retired": true}
	allowedPermissions = map[string]bool{"unknown": true, "internal": true, "public": true}
)

type Asset struct {
	SchemaVersion  string              `yaml:"schema_version" json:"schema_version"`
	ID             string              `yaml:"id" json:"id"`
	Title          string              `yaml:"title,omitempty" json:"title,omitempty"`
	Domain         string              `yaml:"domain" json:"domain"`
	Tags           []string            `yaml:"tags,omitempty" json:"tags,omitempty"`
	Lifecycle      string              `yaml:"lifecycle,omitempty" json:"lifecycle,omitempty"`
	Permission     string              `yaml:"permission" json:"permission"`
	OwnerProject   string              `yaml:"owner_project,omitempty" json:"owner_project,omitempty"`
	Variables      map[string]Variable `yaml:"variables" json:"variables"`
	PromptTemplate string              `yaml:"prompt_template" json:"prompt_template"`
	Constraints    []string            `yaml:"constraints,omitempty" json:"constraints,omitempty"`
	ReviewGuidance string              `yaml:"review_guidance,omitempty" json:"review_guidance,omitempty"`
	SourceRefs     []SourceRef         `yaml:"source_refs,omitempty" json:"source_refs,omitempty"`
}
type Variable struct {
	Type        string `yaml:"type" json:"type"`
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}
type SourceRef struct {
	URI      string `yaml:"uri" json:"uri"`
	Label    string `yaml:"label,omitempty" json:"label,omitempty"`
	Evidence string `yaml:"evidence,omitempty" json:"evidence,omitempty"`
}
type Repository struct {
	db  *gorm.DB
	now func() time.Time
}
type SearchRequest struct {
	Query, Domain, Tag, Lifecycle string
	Limit                         int
}
type Feedback struct {
	FeedbackID, PromptAssetID, VersionID, PromptTemplateHash, ExternalRunRef, Decision, Reason string
	ArtifactRefs                                                                               []string
}
type FeedbackImportResult struct {
	Imported bool
	Record   model.PromptUsageFeedbackRecord
}
type AssetDetails struct {
	Asset      model.PromptAssetRecord            `json:"asset"`
	Version    model.PromptAssetVersionRecord     `json:"version,omitempty"`
	SourceRefs []model.PromptAssetSourceRefRecord `json:"source_refs,omitempty"`
}

func Load(content []byte) (Asset, error) {
	var a Asset
	if err := yaml.Unmarshal(content, &a); err != nil {
		return Asset{}, fmt.Errorf("load prompt asset: %w", err)
	}
	return a, nil
}
func Validate(a Asset) error {
	var probs []string
	add := func(cond bool, msg string) {
		if cond {
			probs = append(probs, msg)
		}
	}
	for _, f := range [][2]string{{"schema_version", a.SchemaVersion}, {"id", a.ID}, {"domain", a.Domain}, {"permission", a.Permission}, {"prompt_template", a.PromptTemplate}} {
		add(strings.TrimSpace(f[1]) == "", f[0]+" is required")
	}
	add(strings.TrimSpace(a.SchemaVersion) != "" && a.SchemaVersion != SchemaVersion, fmt.Sprintf("schema_version must be %q", SchemaVersion))
	add(strings.TrimSpace(a.Lifecycle) != "" && !allowedLifecycles[strings.TrimSpace(a.Lifecycle)], "lifecycle must be one of draft, tested, accepted, promoted, retired")
	add(strings.TrimSpace(a.Permission) != "" && !allowedPermissions[strings.TrimSpace(a.Permission)], "permission must be one of unknown, internal, public")
	add(a.Variables == nil, "variables is required")
	add(a.Variables != nil && len(a.Variables) == 0, "variables must define at least one variable")
	for k, v := range a.Variables {
		add(strings.TrimSpace(k) == "", "variables must not contain an empty name")
		add(strings.TrimSpace(v.Type) == "", fmt.Sprintf("variables[%s].type is required", k))
	}
	for i, ref := range a.SourceRefs {
		add(strings.TrimSpace(ref.URI) == "", fmt.Sprintf("source_refs[%d].uri is required", i))
	}
	if len(probs) > 0 {
		return errors.New(strings.Join(probs, "; "))
	}
	return nil
}
func OpenVaultRepository(root string) (*Repository, error) {
	if err := os.MkdirAll(filepath.Join(root, ".pinax"), 0o755); err != nil {
		return nil, err
	}
	db, err := sqlitedsn.OpenWithSchema(filepath.Join(root, ".pinax", "index.sqlite"), 2, func(db *gorm.DB) error { return db.AutoMigrate(model.AllModels()...) })
	if err != nil {
		return nil, err
	}
	return &Repository{db: db, now: func() time.Time { return time.Now().UTC() }}, nil
}
func IsNotFound(err error) bool { return errors.Is(err, gorm.ErrRecordNotFound) }
func (r *Repository) Create(ctx context.Context, a Asset) (model.PromptAssetRecord, error) {
	if err := Validate(a); err != nil {
		return model.PromptAssetRecord{}, err
	}
	now, lc := r.now().UTC().Format(time.RFC3339), cmp.Or(strings.TrimSpace(a.Lifecycle), "draft")
	sum := sha256.Sum256([]byte(a.PromptTemplate))
	hash := hex.EncodeToString(sum[:])
	vid := a.ID + "@" + hash[:12]
	varsB, _ := json.Marshal(a.Variables)
	consB, _ := json.Marshal(a.Constraints)
	tagsB, _ := json.Marshal(a.Tags)
	rec := model.PromptAssetRecord{PromptAssetID: a.ID, SchemaVersion: a.SchemaVersion, Title: a.Title, Domain: a.Domain, Lifecycle: lc, Permission: a.Permission, OwnerProject: a.OwnerProject, CurrentVersionID: vid, PromptTemplateHash: hash, TagsJSON: string(tagsB), CreatedAt: now, UpdatedAt: now}
	ver := model.PromptAssetVersionRecord{VersionID: vid, PromptAssetID: a.ID, PromptTemplate: a.PromptTemplate, PromptTemplateHash: hash, VariablesJSON: string(varsB), ConstraintsJSON: string(consB), ReviewGuidance: a.ReviewGuidance, CreatedAt: now}
	return rec, r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&rec).Error; err != nil {
			return err
		}
		if err := tx.Create(&ver).Error; err != nil {
			return err
		}
		if len(a.SourceRefs) == 0 {
			return nil
		}
		refs := make([]model.PromptAssetSourceRefRecord, len(a.SourceRefs))
		for i, s := range a.SourceRefs {
			refs[i] = model.PromptAssetSourceRefRecord{PromptAssetID: a.ID, VersionID: vid, URI: s.URI, Label: s.Label, Evidence: s.Evidence}
		}
		return tx.CreateInBatches(refs, 200).Error
	})
}
func (r *Repository) UpdateLifecycle(ctx context.Context, assetID, lc string) (model.PromptAssetRecord, error) {
	if !allowedLifecycles[lc] {
		return model.PromptAssetRecord{}, errors.New("lifecycle must be one of draft, tested, accepted, promoted, retired")
	}
	var rec model.PromptAssetRecord
	if err := r.db.WithContext(ctx).Where("prompt_asset_id = ?", assetID).First(&rec).Error; err != nil {
		return model.PromptAssetRecord{}, err
	}
	rec.Lifecycle, rec.UpdatedAt = lc, r.now().UTC().Format(time.RFC3339)
	return rec, r.db.WithContext(ctx).Save(&rec).Error
}
func (r *Repository) Resolve(ctx context.Context, ref string) (model.PromptAssetRecord, error) {
	id := strings.TrimPrefix(strings.TrimSpace(ref), "pinax://prompt/")
	if id == "" {
		return model.PromptAssetRecord{}, errors.New("prompt asset id is required")
	}
	var rec model.PromptAssetRecord
	return rec, r.db.WithContext(ctx).Where("prompt_asset_id = ?", id).First(&rec).Error
}
func (r *Repository) Details(ctx context.Context, ref string) (AssetDetails, error) {
	rec, err := r.Resolve(ctx, ref)
	if err != nil {
		return AssetDetails{}, err
	}
	det := AssetDetails{Asset: rec}
	if rec.CurrentVersionID != "" {
		if err := r.db.WithContext(ctx).Where("version_id = ?", rec.CurrentVersionID).First(&det.Version).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return AssetDetails{}, err
		}
	}
	return det, r.db.WithContext(ctx).Where("prompt_asset_id = ?", rec.PromptAssetID).Find(&det.SourceRefs).Error
}
func (r *Repository) Search(ctx context.Context, req SearchRequest) ([]model.PromptAssetRecord, error) {
	var rows []model.PromptAssetRecord
	tx := r.db.WithContext(ctx)
	if req.Domain != "" {
		tx = tx.Where("domain = ?", req.Domain)
	}
	if req.Lifecycle != "" {
		tx = tx.Where("lifecycle = ?", req.Lifecycle)
	}
	if err := tx.Find(&rows).Error; err != nil {
		return nil, err
	}
	needle, tag, out := strings.ToLower(strings.TrimSpace(req.Query)), strings.ToLower(strings.TrimSpace(req.Tag)), make([]model.PromptAssetRecord, 0, len(rows))
	for _, rec := range rows {
		var tags []string
		hasTag := tag == "" || (json.Unmarshal([]byte(rec.TagsJSON), &tags) == nil && slices.ContainsFunc(tags, func(v string) bool { return strings.ToLower(v) == tag })) || strings.Contains(strings.ToLower(rec.TagsJSON), tag)
		if hasTag && (needle == "" || strings.Contains(strings.ToLower(rec.PromptAssetID+" "+rec.Title+" "+rec.Domain+" "+rec.OwnerProject), needle)) {
			out = append(out, rec)
		}
	}
	slices.SortFunc(out, func(a, b model.PromptAssetRecord) int { return cmp.Compare(a.PromptAssetID, b.PromptAssetID) })
	if req.Limit > 0 && len(out) > req.Limit {
		out = out[:req.Limit]
	}
	return out, nil
}
func (r *Repository) ImportFeedback(ctx context.Context, fb Feedback) (FeedbackImportResult, error) {
	if strings.TrimSpace(fb.FeedbackID) == "" || strings.TrimSpace(fb.PromptAssetID) == "" {
		return FeedbackImportResult{}, errors.New("feedback_id and prompt_asset_id are required")
	}
	var ex model.PromptUsageFeedbackRecord
	if err := r.db.WithContext(ctx).Where("feedback_id = ?", fb.FeedbackID).First(&ex).Error; err == nil {
		return FeedbackImportResult{Imported: false, Record: ex}, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return FeedbackImportResult{}, err
	}
	artB, _ := json.Marshal(fb.ArtifactRefs)
	rec := model.PromptUsageFeedbackRecord{FeedbackID: fb.FeedbackID, PromptAssetID: fb.PromptAssetID, VersionID: fb.VersionID, PromptTemplateHash: fb.PromptTemplateHash, ExternalRunRef: fb.ExternalRunRef, Decision: fb.Decision, Reason: fb.Reason, ArtifactRefsJSON: string(artB), ImportedAt: r.now().UTC().Format(time.RFC3339)}
	return FeedbackImportResult{Imported: true, Record: rec}, r.db.WithContext(ctx).Create(&rec).Error
}
