package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	pinaxassets "github.com/yeisme/pinax/internal/assets"
	pinaxconfig "github.com/yeisme/pinax/internal/config"
	"github.com/yeisme/pinax/internal/domain"
	noteindex "github.com/yeisme/pinax/internal/index"
	pinaxcloud "github.com/yeisme/pinax/internal/remote"
	"go.yaml.in/yaml/v3"
)

const (
	drivebridgeBinaryName                   = "drivebridge"
	drivebridgeAttachSchemaVersion          = "pinax.drivebridge_attach.v1"
	drivebridgeConsumerPinax                = "pinax"
	drivebridgePurposeVault                 = "vault"
	drivebridgeContentModeNone              = "none"
	drivebridgeContentModeAdoptLocal        = "adopt_local"
	drivebridgeContentModeAdoptS3           = "adopt_s3"
	drivebridgeContentModeProviderPlaintext = "provider-plaintext"
	drivebridgeContentModeOpaqueEncrypted   = "opaque_encrypted"
	drivebridgePinaxVaultMarker             = ".drivebridge-pinax-vault.json"
)

type drivebridgeEnvelope struct {
	SpecVersion                    string `json:"spec_version"`
	Mode, Command, Status, Summary string
	Data                           json.RawMessage
	Error                          *struct{ Code, Message string }
}
type drivebridgeAdoptRecord struct {
	Consumer, Kind, Space, Location string
	Copied                          bool
}
type drivebridgeSpace struct {
	ID, Backend string
	LocalRoot   string `json:"local_root"`
	Adopt       *struct{ Consumer, Kind, Location string }
}
type drivebridgeFile struct {
	Ref, Name, Dir, Version, SHA256 string
	SpaceID                         string `json:"space_id"`
	SizeBytes                       int64  `json:"size_bytes"`
	Directory                       bool   `json:"is_directory"`
}

func drivebridgeInstalled() bool { _, err := exec.LookPath(drivebridgeBinaryName); return err == nil }
func validDrivebridgeToken(v string) bool {
	return v != "" && !strings.HasPrefix(v, "-") && v != "." && v != ".." && !strings.ContainsAny(v, "/\\")
}
func loadDrivebridgeAttach(root string) (domain.DrivebridgeAttach, bool, error) {
	b, err := os.ReadFile(filepath.Join(root, ".pinax", "drivebridge-attach.yaml"))
	if errors.Is(err, os.ErrNotExist) || err != nil {
		return domain.DrivebridgeAttach{}, false, scPick[error](errors.Is(err, os.ErrNotExist), nil, err)
	}
	var rec domain.DrivebridgeAttach
	if err := yaml.Unmarshal(b, &rec); err != nil {
		return domain.DrivebridgeAttach{}, false, err
	}
	rec.SchemaVersion = trimmedOr(rec.SchemaVersion, drivebridgeAttachSchemaVersion)
	return rec, true, nil
}
func saveDrivebridgeAttach(root string, rec domain.DrivebridgeAttach) error {
	rec.SchemaVersion = drivebridgeAttachSchemaVersion
	b, err := yaml.Marshal(rec)
	if err != nil {
		return err
	}
	return atomicWriteFile(filepath.Join(root, ".pinax", "drivebridge-attach.yaml"), b, 0o644)
}
func runDrivebridgeJSON(ctx context.Context, args ...string) (json.RawMessage, string, error) {
	cmd := exec.CommandContext(ctx, drivebridgeBinaryName, append([]string{"--json"}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	var env drivebridgeEnvelope
	parseErr := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &env)
	if runErr != nil {
		if parseErr == nil && env.Error != nil && env.Error.Code != "" {
			return nil, env.Error.Message, cmdErr(env.Error.Code, env.Error.Message, "See drivebridge "+strings.Join(args, " ")+" output for the owner-side remediation")
		}
		return nil, "", cmdErr("drivebridge_invocation_failed", trimmedOr(stderr.String(), trimmedOr(stdout.String(), runErr.Error())), "Check the DriveBridge CLI installation with drivebridge doctor")
	}
	if parseErr != nil {
		return nil, "", cmdErr("drivebridge_invocation_failed", "DriveBridge CLI output was not a valid machine envelope", "Upgrade DriveBridge and retry; this Pinax version requires the storage adopt contract")
	}
	if env.Status != "success" {
		code, msg := "drivebridge_invocation_failed", env.Summary
		if env.Error != nil && env.Error.Code != "" {
			code, msg = env.Error.Code, env.Error.Message
		}
		return nil, msg, cmdErr(code, msg, "Run drivebridge doctor to inspect the DriveBridge state")
	}
	return env.Data, env.Summary, nil
}
func drivebridgeCall[T any](ctx context.Context, badPayloadMsg string, args ...string) (T, error) {
	var out T
	data, _, err := runDrivebridgeJSON(ctx, args...)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, scPick[error](badPayloadMsg != "", cmdErr("drivebridge_invocation_failed", badPayloadMsg, "Upgrade DriveBridge and retry"), err)
	}
	return out, nil
}
func attachTargetLocation(root string, profile domain.StorageProfile) (string, domain.DrivebridgeLocation, string, error) {
	if profile.Backend == "s3" {
		if profile.S3 == nil || strings.TrimSpace(profile.S3.Bucket) == "" {
			return "", domain.DrivebridgeLocation{}, "", cmdErr("s3_config_incomplete", "S3 storage backend requires bucket and region", "Rerun pinax storage set s3 --bucket <bucket> --region <region>")
		}
		return "s3", domain.DrivebridgeLocation{Bucket: profile.S3.Bucket, Prefix: strings.Trim(filepath.ToSlash(strings.TrimSpace(profile.S3.Prefix)), "/")}, drivebridgeContentModeAdoptS3, nil
	}
	storageRoot := root
	if profile.Local != nil {
		storageRoot = trimmedOr(profile.Local.Root, root)
	}
	abs, err := filepath.Abs(storageRoot)
	return "local", domain.DrivebridgeLocation{Root: filepath.Clean(abs)}, drivebridgeContentModeAdoptLocal, err
}
func drivebridgeLocationString(loc domain.DrivebridgeLocation) string {
	return scPick(loc.Bucket != "", strings.Trim(loc.Bucket+"/"+loc.Prefix, "/"), loc.Root)
}
func checkDrivebridgeSpace(root, space string) {
	scGuard(validDrivebridgeToken(space), "invalid_drivebridge_space", "DriveBridge space must not look like a flag or a path", "The space name must not start with a dash and must not contain separators or dot segments")
	if existing, attached, err := loadDrivebridgeAttach(root); err == nil && attached && existing.Space != space {
		scGuard(false, "drivebridge_already_attached", "This vault is already attached to DriveBridge space "+existing.Space, "Run pinax storage detach-drivebridge first; silently re-attaching another space abandons the previous owner-side adopt")
	}
}
func downloadDrivebridgeToTarget(ctx context.Context, ref, target, wantVer, wantSHA string, restat bool) (string, error) {
	tmp := target + ".pinax-download"
	fail := func(kind string, err error) (string, error) { _ = os.Remove(tmp); return kind, err }
	if _, _, err := runDrivebridgeJSON(ctx, "download", "--ref", ref, "--out", tmp); err != nil {
		return fail("transfer", err)
	}
	if restat {
		if after, err := drivebridgeStat(ctx, ref); err != nil || after.Version != wantVer || after.SHA256 != wantSHA {
			return fail("version", nil)
		}
	}
	if wantSHA != "" && fileSHA256OrEmpty(tmp) != wantSHA {
		return fail("version", nil)
	}
	if _, err := os.Stat(target); err == nil {
		return fail("conflict", nil)
	}
	if err := os.Rename(tmp, target); err != nil {
		return fail("transfer", err)
	}
	return "", nil
}
func (s *Service) AttachDrivebridge(ctx context.Context, req DrivebridgeAttachRequest) (domain.Projection, error) {
	const cmd = "storage.attach_drivebridge"
	return scVault(cmd, req.VaultPath, true, func(root string) (domain.Projection, error) {
		space := strings.TrimSpace(req.Space)
		scGuard(space != "", "argument_required", "attach-drivebridge requires a DriveBridge space", "pinax storage attach-drivebridge --space <space> --vault <vault> --json")
		checkDrivebridgeSpace(root, space)
		kind, location, contentMode, err := attachTargetLocation(root, scVal(loadStorageProfile(root)))
		scOK(err)
		scGuard(drivebridgeInstalled(), "drivebridge_not_installed", "DriveBridge CLI was not found on PATH", "Install DriveBridge first; pinax storage set|status|doctor keep working without it")
		wantLocation := drivebridgeLocationString(location)
		for _, rec := range scVal(drivebridgeCall[struct{ Adopts []drivebridgeAdoptRecord }](ctx, "DriveBridge adopt status payload was unreadable", "storage", "adopt", "status")).Adopts {
			if rec.Space == space {
				scGuard(rec.Kind != "onedrive" && rec.Kind != "gdrive", "drivebridge_working_copy_opt_in_required", "DriveBridge space "+space+" is a "+rec.Kind+" provider space", "Run pinax storage bind-working-copy --provider "+rec.Kind+" --space "+space+" to opt in to a plaintext working copy")
				scGuard(rec.Location == wantLocation, "drivebridge_location_mismatch", "DriveBridge space "+space+" already adopts "+rec.Location+" but the current storage profile points at "+wantLocation, "Attach the same location as pinax storage set, or pick a different --space")
			}
		}
		adoptArgs, remote := []string{"storage", "adopt", "--kind", kind, "--consumer", drivebridgeConsumerPinax, "--space", space}, strings.TrimSpace(req.Remote)
		if kind == "local" {
			adoptArgs = append(adoptArgs, "--root", location.Root)
		} else {
			remote = trimmedOr(remote, "pinax-s3-"+trimmedOr(strings.Map(func(r rune) rune {
				return scPick(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_', r, '-')
			}, strings.ToLower(location.Bucket)), "pinax"))
			adoptArgs = append(adoptArgs, "--remote", remote, "--remote-path", wantLocation, "--local-root", root)
		}
		data, _, err := runDrivebridgeJSON(ctx, adoptArgs...)
		scOK(err)
		var adopted drivebridgeAdoptRecord
		scGuard(json.Unmarshal(data, &adopted) == nil && adopted.Location == wantLocation, "drivebridge_location_mismatch", "DriveBridge adopted a different location than the current storage profile", "Attach the same location as pinax storage set, or pick a different --space")
		if location.Bucket != "" {
			location.Remote = remote
		}
		record := domain.DrivebridgeAttach{SchemaVersion: drivebridgeAttachSchemaVersion, Consumer: drivebridgeConsumerPinax, Space: space, Kind: kind, Purpose: drivebridgePurposeVault, Location: location, IdempotencyKey: "adopt:pinax:" + kind + ":" + space, ContentMode: contentMode, AttachedAt: s.now().Format(time.RFC3339)}
		scOK(saveDrivebridgeAttach(root, record))
		appendEventWarned(root, cmd, "success", map[string]string{"space": space, "kind": kind, "content_mode": contentMode})
		return projWith(cmd, "DriveBridge 已零拷贝挂接当前存储位置。", map[string]any{"attach": record, "copied": false}, []string{".pinax/drivebridge-attach.yaml"}, acts("doctor", fmt.Sprintf("pinax storage doctor --vault %s --json", shellQuote(root))), "drivebridge_attached", "true", "drivebridge_space", space, "drivebridge_kind", kind, "drivebridge_content_mode", contentMode, "drivebridge_location_match", "true", "copied", "false")
	})
}
func (s *Service) DetachDrivebridge(ctx context.Context, req DrivebridgeDetachRequest) (domain.Projection, error) {
	const cmd = "storage.detach_drivebridge"
	return scVault(cmd, req.VaultPath, false, func(root string) (domain.Projection, error) {
		record, attached, err := loadDrivebridgeAttach(root)
		scOK(err)
		scGuard(attached, "drivebridge_not_attached", "This vault has no DriveBridge attach record", "Run pinax storage attach-drivebridge --space <space> first")
		var warnings []domain.ProjectionWarning
		if _, _, releaseErr := runDrivebridgeJSON(ctx, "storage", "unadopt", "--consumer", drivebridgeConsumerPinax, "--space", record.Space); releaseErr != nil {
			warnings = append(warnings, domain.ProjectionWarning{Code: "drivebridge_release_unavailable", Message: "DriveBridge did not release the adopt record: " + releaseErr.Error() + ". The owner-side record is harmless (zero copy) and the storage backend is unchanged."})
		}
		if err := os.Remove(filepath.Join(root, ".pinax", "drivebridge-attach.yaml")); err != nil && !errors.Is(err, os.ErrNotExist) {
			scOK(err)
		}
		appendEventWarned(root, cmd, "success", map[string]string{"space": record.Space})
		backend := ""
		if profile, err := loadStorageProfile(root); err == nil {
			backend = profile.Backend
		}
		p, _ := projWith(cmd, "DriveBridge attach 记录已移除。", nil, nil, acts("status", fmt.Sprintf("pinax storage status --vault %s --json", shellQuote(root))), "drivebridge_attached", "false", "space", record.Space, "backend", backend)
		p.Warnings = warnings
		return p, nil
	})
}
func (s *Service) BindWorkingCopy(ctx context.Context, req DrivebridgeBindWorkingCopyRequest) (domain.Projection, error) {
	const cmd = "storage.bind_working_copy"
	return scVault(cmd, req.VaultPath, true, func(root string) (domain.Projection, error) {
		provider, space := strings.TrimSpace(req.Provider), strings.TrimSpace(req.Space)
		scGuard(provider == "onedrive" || provider == "gdrive", "argument_required", "bind-working-copy requires --provider onedrive or --provider gdrive", "pinax storage bind-working-copy --provider onedrive --space <space> --vault <vault> --json")
		scGuard(space != "", "argument_required", "bind-working-copy requires a DriveBridge space", "pinax storage bind-working-copy --provider "+provider+" --space <space> --vault <vault> --json")
		scGuard(validDrivebridgeToken(space), "invalid_drivebridge_space", "DriveBridge space must not look like a flag or a path", "The space name must not start with a dash and must not contain separators or dot segments")
		scGuard(drivebridgeInstalled(), "drivebridge_not_installed", "DriveBridge CLI was not found on PATH", "Install DriveBridge and onboard the provider space (drivebridge auth --auto, then drivebridge setup)")
		found := false
		for _, sp := range scVal(drivebridgeCall[struct{ Spaces []drivebridgeSpace }](ctx, "", "space", "list")).Spaces {
			if sp.ID == space {
				scGuard(sp.Backend == provider, "drivebridge_location_mismatch", "DriveBridge space "+space+" has backend "+sp.Backend+", not "+provider, "Bind a "+provider+" space, or onboard it with drivebridge auth --auto and drivebridge setup")
				if sp.Adopt != nil && sp.Adopt.Consumer == drivebridgeConsumerPinax && (sp.Adopt.Kind == "local" || sp.Adopt.Kind == "s3") {
					scGuard(false, "drivebridge_location_mismatch", "DriveBridge space "+space+" is already the adopted Pinax owner storage ("+sp.Adopt.Kind+")", "Use a separate provider space for the plaintext working copy")
				}
				found = true
				break
			}
		}
		scGuard(found, "drivebridge_space_not_found", "DriveBridge space "+space+" ("+provider+") was not found", "Onboard the provider with drivebridge auth --auto and drivebridge setup, then retry")
		checkDrivebridgeSpace(root, space)
		record := domain.DrivebridgeAttach{SchemaVersion: drivebridgeAttachSchemaVersion, Consumer: drivebridgeConsumerPinax, Space: space, Kind: provider, Purpose: drivebridgePurposeVault, IdempotencyKey: "working-copy:pinax:" + provider + ":" + space, ContentMode: drivebridgeContentModeProviderPlaintext, AttachedAt: s.now().Format(time.RFC3339)}
		scOK(saveDrivebridgeAttach(root, record))
		appendEventWarned(root, cmd, "success", map[string]string{"space": space, "provider": provider, "content_mode": drivebridgeContentModeProviderPlaintext})
		p, _ := projWith(cmd, "已显式绑定网盘明文工作副本（opt-in）。", map[string]any{"attach": record}, []string{".pinax/drivebridge-attach.yaml"}, acts("doctor", fmt.Sprintf("pinax storage doctor --vault %s --json", shellQuote(root))), "drivebridge_attached", "true", "drivebridge_space", space, "drivebridge_kind", provider, "drivebridge_content_mode", drivebridgeContentModeProviderPlaintext)
		p.Warnings = []domain.ProjectionWarning{{Code: "drivebridge_provider_plaintext", Message: "The bound working copy stores note bytes in plaintext on " + provider + ". This is not Capsa encrypted sync and note add still writes locally first."}}
		return p, nil
	})
}
func fileSHA256OrEmpty(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func drivebridgeStat(ctx context.Context, ref string) (drivebridgeFile, error) {
	file, err := drivebridgeCall[drivebridgeFile](ctx, "DriveBridge stat payload was unreadable", "stat", "--ref", ref)
	file.SHA256 = strings.ToLower(strings.TrimSpace(file.SHA256))
	return file, err
}
func (s *Service) StorageHydrate(ctx context.Context, req DrivebridgeHydrateRequest) (domain.Projection, error) {
	const cmd = "storage.hydrate"
	return scVault(cmd, req.VaultPath, false, func(root string) (domain.Projection, error) {
		record, attached, err := loadDrivebridgeAttach(root)
		scOK(err)
		scGuard(attached, "drivebridge_not_attached", "This vault has no DriveBridge attach record to hydrate from", "Run pinax storage attach-drivebridge --space <space> or pinax storage bind-working-copy first")
		if space := strings.TrimSpace(req.Space); space != "" {
			scGuard(space == record.Space, "drivebridge_location_mismatch", "Requested space "+space+" does not match the attached space "+record.Space, "Hydrate from the attached space, or detach and re-attach")
		}
		if record.Kind == "local" {
			info, statErr := os.Stat(record.Location.Root)
			scGuard(statErr == nil && info.IsDir(), "drivebridge_local_unreachable", "The adopted local root "+record.Location.Root+" is not visible on this machine", "Attach the same prefix as S3 (pinax storage set s3 + attach-drivebridge) or bind an explicit working copy; DriveBridge cannot read a client disk remotely")
		}
		scGuard(drivebridgeInstalled(), "drivebridge_not_installed", "DriveBridge CLI was not found on PATH", "Install DriveBridge first; hydrate transfers bytes through the DriveBridge file plane")
		listed := scVal(drivebridgeCall[struct{ Files []drivebridgeFile }](ctx, "", "ls", "--space", record.Space))
		p := domain.NewProjection(cmd, "已从 DriveBridge 重建工作副本。")
		downloaded, unchanged, conflicts, failures, skipProtected, skipUnsafe, skipUnverified := 0, 0, 0, 0, 0, 0, 0
		warn := func(code, msg string) {
			p.Warnings = append(p.Warnings, domain.ProjectionWarning{Code: code, Message: msg})
		}
		for _, file := range listed.Files {
			if file.Directory {
				continue
			}
			rel := path.Join(filepath.ToSlash(file.Dir), file.Name)
			if !filepath.IsLocal(filepath.FromSlash(rel)) {
				skipUnsafe++
				continue
			}
			if rel == ".pinax" || strings.HasPrefix(rel, ".pinax/") {
				skipProtected++
				continue
			}
			if file.SHA256 = strings.ToLower(strings.TrimSpace(file.SHA256)); file.SHA256 == "" {
				skipUnverified++
				warn("hydrate_unverifiable_file", rel+" has no sha256 in the DriveBridge listing; hydrate only lands verifiable files")
				continue
			}
			target := filepath.Join(root, filepath.FromSlash(rel))
			if fileSHA256OrEmpty(target) == file.SHA256 {
				unchanged++
				continue
			}
			if _, err := os.Stat(target); err == nil {
				conflicts++
				warn("hydrate_local_conflict", rel+" has uncommitted local edits; DriveBridge never merges content automatically")
				continue
			}
			switch kind, dErr := downloadDrivebridgeToTarget(ctx, file.Ref, target, file.Version, file.SHA256, true); kind {
			case "":
				downloaded++
			case "conflict":
				conflicts++
				warn("hydrate_local_conflict", rel+" changed locally while hydrating; DriveBridge never merges content automatically")
			case "version":
				failures++
				warn("file_version_changed", rel+" changed while hydrating; the pinned version is kept and local edits are untouched")
			default:
				failures++
				warn("hydrate_transfer_failed", rel+": "+dErr.Error())
			}
		}
		setNonEmptyFacts(p.Facts, "drivebridge_space", record.Space, "drivebridge_kind", record.Kind, "files_listed", intFact(len(listed.Files)), "files_downloaded", intFact(downloaded), "files_unchanged", intFact(unchanged), "files_conflict", intFact(conflicts), "files_failed", intFact(failures), "protected_skipped", intFact(skipProtected), "unsafe_paths_skipped", intFact(skipUnsafe), "unverified_skipped", intFact(skipUnverified), "remote_write", "false")
		if downloaded > 0 || unchanged > 0 {
			if _, err := s.IndexRefresh(ctx, IndexRefreshRequest{VaultPath: root}); err != nil {
				warn("index_refresh_failed", err.Error())
			} else {
				p.Facts["index_refreshed"] = "true"
			}
		}
		if conflicts > 0 || failures > 0 {
			p.Status, p.Actions = "partial", acts("repair", fmt.Sprintf("pinax repair plan --vault %s --save", shellQuote(root)), "conflicts", fmt.Sprintf("pinax sync conflicts --vault %s --json", shellQuote(root)))
		} else {
			p.Actions = acts("validate", fmt.Sprintf("pinax vault validate --vault %s --json", shellQuote(root)))
		}
		p.Data = map[string]any{"space": record.Space, "kind": record.Kind, "downloaded": downloaded, "unchanged": unchanged, "conflicts": conflicts, "failures": failures, "protected_skipped": skipProtected, "capsa_remote_write": false}
		return p, nil
	})
}
func remoteAPIConfigured(root string) bool {
	if strings.TrimSpace(os.Getenv("PINAX_API_URL")) != "" {
		return true
	}
	paths := pinaxconfig.ResolvePaths(pinaxconfig.PathOptions{VaultPath: root})
	res, err := pinaxconfig.Load(pinaxconfig.LoadOptions{VaultPath: root, UserConfigPath: paths.User, ProjectConfigPath: paths.Project})
	return err == nil && strings.TrimSpace(res.Config.Remote.APIURL) != ""
}
func drivebridgeAttachmentFacts(root string) (map[string]string, domain.DrivebridgeAttach, bool) {
	facts := map[string]string{"capsa_sync_configured": boolFact(pinaxcloud.Doctor(root).Configured), "remote_api_configured": boolFact(remoteAPIConfigured(root))}
	record, attached, err := loadDrivebridgeAttach(root)
	if err != nil || !attached {
		facts["drivebridge_attached"], facts["drivebridge_content_mode"] = "false", drivebridgeContentModeNone
		if err != nil {
			facts["drivebridge_attach_unreadable"] = "true"
		}
		return facts, domain.DrivebridgeAttach{}, false
	}
	facts["drivebridge_attached"], facts["drivebridge_space"], facts["drivebridge_kind"], facts["drivebridge_content_mode"] = "true", record.Space, record.Kind, record.ContentMode
	if record.ContentMode == drivebridgeContentModeProviderPlaintext {
		facts["drivebridge_location_match"] = "true"
		return facts, record, true
	}
	match := false
	if profile, err := loadStorageProfile(root); err == nil {
		if _, want, _, err := attachTargetLocation(root, profile); err == nil {
			match = drivebridgeLocationString(want) == drivebridgeLocationString(record.Location)
		}
	}
	facts["drivebridge_location_match"] = boolFact(match)
	if record.Kind == "s3" {
		if state, err := pinaxcloud.Load(root); err == nil && state.Config.S3 != nil {
			if capsaLoc := strings.Trim(state.Config.S3.Bucket+"/"+strings.Trim(filepath.ToSlash(state.Config.S3.Prefix), "/"), "/"); capsaLoc != "" && capsaLoc == drivebridgeLocationString(record.Location) {
				facts["drivebridge_content_mode"] = drivebridgeContentModeOpaqueEncrypted
			}
		}
	}
	return facts, record, true
}
func drivebridgeAttachmentFactsOnly(root string) map[string]string {
	facts, _, _ := drivebridgeAttachmentFacts(root)
	return facts
}
func ParseDrivebridgeRef(raw string) (space, fileID, version string, err error) {
	u, parseErr := url.Parse(strings.TrimSpace(raw))
	if parseErr != nil || u.Scheme != "drivebridge" || u.Host == "" {
		return "", "", "", cmdErr("invalid_drivebridge_ref", "DriveBridge references must look like drivebridge://<space>/<file-id>@<version>", "Pin the reference with drivebridge stat/pin and register the full URI")
	}
	fileID, version, ok := strings.Cut(strings.Trim(u.Path, "/"), "@")
	if !ok || fileID == "" || version == "" {
		return "", "", "", cmdErr("invalid_drivebridge_ref", "DriveBridge references must look like drivebridge://<space>/<file-id>@<version>", "The file id and pinned version are both required")
	}
	if !validDrivebridgeToken(u.Host) || !validDrivebridgeToken(fileID) || !validDrivebridgeToken(version) {
		return "", "", "", cmdErr("invalid_drivebridge_ref", "DriveBridge reference components must not look like flags or paths", "The space, file id, and version must not start with a dash and must not contain separators or dot segments")
	}
	return u.Host, fileID, version, nil
}
func (s *Service) ConsumeDrivebridgeAsset(ctx context.Context, req AssetRequest) (domain.Projection, error) {
	const cmd = "asset.consume_drivebridge"
	return scVault(cmd, req.VaultPath, false, func(root string) (domain.Projection, error) {
		asset, _, err := noteindex.FindAsset(root, req.Ref)
		if err != nil {
			if asset, err = pinaxassets.Find(root, req.Ref); err != nil {
				scGuard(false, domain.ErrorCodeAssetNotFound, "Asset not found", fmt.Sprintf("pinax asset list --vault %s --json", shellQuote(root)))
			}
		} else if asset.Drivebridge == nil {
			if m, mErr := pinaxassets.Find(root, asset.Path); mErr == nil && m.Drivebridge != nil {
				asset.Drivebridge = m.Drivebridge
			}
		}
		pinned := asset.Drivebridge
		scGuard(pinned != nil, "drivebridge_ref_missing", "Asset has no pinned DriveBridge reference", "Register one with pinax asset add <file> --register --drivebridge-ref drivebridge://<space>/<file-id>@<version>")
		pinned.SHA256 = strings.ToLower(strings.TrimSpace(pinned.SHA256))
		_, attached, attachErr := loadDrivebridgeAttach(root)
		scGuard(attachErr == nil, "drivebridge_attach_unreadable", "The DriveBridge attach record could not be read", "Repair or remove .pinax/drivebridge-attach.yaml (pinax storage detach-drivebridge removes it), then re-attach with pinax storage attach-drivebridge")
		scGuard(attached, "drivebridge_not_attached", "This vault has no active DriveBridge attach record; new cross-project reads are refused", "Re-attach with pinax storage attach-drivebridge; landed vault copies remain usable offline")
		scGuard(drivebridgeInstalled(), "drivebridge_not_installed", "DriveBridge CLI was not found on PATH", "Install DriveBridge first; consuming a pinned reference goes through the DriveBridge file plane")
		current := scVal(drivebridgeStat(ctx, pinned.FileID))
		scGuard(current.Version == pinned.Version && (pinned.SHA256 == "" || current.SHA256 == pinned.SHA256), "file_version_changed", "DriveBridge file "+pinned.FileID+" changed after pinning (pinned version "+pinned.Version+", current "+current.Version+")", "Re-pin the new version explicitly; landed vault copies were not modified")
		target := filepath.Join(root, filepath.FromSlash(asset.Path))
		if _, err := os.Stat(target); err == nil {
			scGuard(pinned.SHA256 == "" || fileSHA256OrEmpty(target) == pinned.SHA256, "asset_landed_conflict", "Landed vault copy of "+asset.Path+" differs from the pinned version; refusing to overwrite", "Run pinax asset repair-plan --vault <vault> to reconcile the landed copy")
		} else {
			scOK(os.MkdirAll(filepath.Dir(target), 0o755))
			switch kind, dErr := downloadDrivebridgeToTarget(ctx, pinned.FileID, target, pinned.Version, pinned.SHA256, false); kind {
			case "version":
				scGuard(false, "file_version_changed", "Downloaded bytes for "+asset.Path+" do not match the pinned sha256", "Re-pin the reference; no partial copy was kept")
			case "conflict":
				scGuard(false, "asset_landed_conflict", "Landed vault copy of "+asset.Path+" reappeared during download; refusing to overwrite", "Run pinax asset repair-plan --vault <vault> to reconcile the landed copy")
			case "transfer":
				scOK(dErr)
			}
		}
		appendEventWarned(root, cmd, "success", map[string]string{"asset": asset.ID, "file_id": pinned.FileID, "version": pinned.Version})
		return projWith(cmd, "DriveBridge 引用已校验并落地。", map[string]any{"asset": asset.ID, "drivebridge": pinned}, []string{asset.Path}, nil, "asset", asset.ID, "drivebridge_file_id", pinned.FileID, "version", pinned.Version, "landed", "true")
	})
}
func ensureVaultContentDir(p string) error {
	info, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(p, 0o755)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, statErr := os.Stat(p)
		if statErr != nil {
			return cmdErr("content_unmounted", "notes path is a dangling symlink", "Run drivebridge mount vault --preset pinax in a user terminal, then retry pinax init")
		}
		return scPick[error](target.IsDir(), nil, fmt.Errorf("notes exists and is not a directory"))
	}
	return scPick[error](info.IsDir(), nil, fmt.Errorf("notes exists and is not a directory"))
}
func mergeMountedVaultFacts(p *domain.Projection, root string) {
	facts := map[string]string{"control_plane_local": "false", "content_mount": "none", "content_writable": "false", "drivebridge_preset": "none"}
	if info, err := os.Lstat(filepath.Join(root, ".pinax")); err == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
		facts["control_plane_local"] = "true"
	}
	if f, err := os.Open(filepath.Join(root, drivebridgePinaxVaultMarker)); err == nil {
		body, rerr := io.ReadAll(io.LimitReader(f, 64*1024+1))
		_ = f.Close()
		if rerr == nil && len(body) <= 64*1024 && strings.Contains(string(body), "pinax-vault") {
			facts["drivebridge_preset"] = "pinax-vault"
		}
	}
	notes := filepath.Join(root, "notes")
	if info, err := os.Lstat(notes); err != nil {
		facts["content_mount"] = "unmounted"
	} else if info.Mode()&os.ModeSymlink != 0 {
		if target, serr := os.Stat(notes); serr != nil || !target.IsDir() {
			facts["content_mount"] = "unmounted"
		} else {
			facts["content_mount"] = scPick(facts["drivebridge_preset"] == "pinax-vault", "drivebridge_path", "unknown_fuse")
		}
	} else if !info.IsDir() {
		facts["content_mount"] = "unmounted"
	} else if facts["drivebridge_preset"] == "pinax-vault" {
		facts["content_mount"] = "drivebridge_path"
	}
	if facts["content_mount"] != "unmounted" {
		if f, err := os.CreateTemp(notes, ".pinax-doctor-*"); err == nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
			facts["content_writable"] = "true"
		}
	}
	for k, v := range facts {
		p.Facts[k] = v
	}
}
func controlPlaneOnRemoteIssue(root string) []domain.Issue {
	if info, err := os.Lstat(filepath.Join(root, ".pinax")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	return []domain.Issue{{Code: "control_plane_on_remote", Path: ".pinax", Message: "Pinax control plane is a symlink; keep .pinax on local disk, not on the mounted content tree"}}
}
