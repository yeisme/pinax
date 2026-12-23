package app

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/yeisme/pinax/internal/domain"
	pinaxprofile "github.com/yeisme/pinax/internal/profile"
	pinaxcloud "github.com/yeisme/pinax/internal/remote"
)

const (
	syncTargetCapsa      = "capsa"
	syncTargetCloud      = "cloud"
	syncTargetPinaxCloud = "pinax-cloud"
)

type scTryErr struct{ err error }

func scOK(err error) {
	if hasErr(err) {
		panic(scTryErr{err})
	}
}
func scVal[T any](v T, err error) T {
	scOK(err)
	return v
}
func scGuard(ok bool, code, msg, hint string) {
	if !ok {
		panic(scTryErr{cmdErr(code, msg, hint)})
	}
}
func scCatch(errp *error) {
	if r := recover(); r != nil {
		if te, ok := r.(scTryErr); ok {
			*errp = te.err
			return
		}
		panic(r)
	}
}
func scPick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func withVault(cmd, vaultPath string, ensure bool, fn func(root string) (domain.Projection, error)) (domain.Projection, error) {
	root, err := cleanVaultPath(vaultPath)
	if err != nil {
		return errProj(cmd, err)
	}
	if ensure {
		if err := ensureVaultAssets(root); err != nil {
			return errProj(cmd, err)
		}
	}
	return fn(root)
}
func scVault(cmd, vaultPath string, ensure bool, fn func(root string) (domain.Projection, error)) (domain.Projection, error) {
	return withVault(cmd, vaultPath, ensure, func(root string) (p domain.Projection, e error) {
		defer func() {
			if r := recover(); r != nil {
				if te, ok := r.(scTryErr); ok {
					p, e = errProj(cmd, te.err)
					return
				}
				panic(r)
			}
		}()
		return fn(root)
	})
}

var SupportedSyncCapabilities = map[string]bool{"repository-encrypted-s3-v1": true, "capsa-remote-commit-v1": true, "pull-only-bootstrap-v1": true}

func syncCapabilityGate(_ string) error {
	return nil
}
func cloudStateProjection(cmd, summary string, state pinaxcloud.State, actionName, actionCmd string, extraFacts ...string) domain.Projection {
	p := domain.NewProjection(cmd, summary)
	encRef := strings.TrimSpace(pinaxcloud.EncryptionSecretRef(state.Config))
	setNonEmptyFacts(p.Facts, "configured", "true", "backend_kind", trimmedOr(state.Config.BackendKind, "server"), "endpoint", state.Config.Endpoint, "workspace_id", state.Config.WorkspaceID, "device_id", state.Config.DeviceID, "session_status", state.Session.Status, "secret_ref_configured", boolFact(strings.TrimSpace(state.Config.SecretRef) != ""), "encryption_secret_ref_configured", boolFact(encRef != ""), "encryption_secret_persistence", scPick(strings.HasPrefix(encRef, "stored://"), "user_config", scPick(encRef != "", "configured_ref", "")))
	setNonEmptyFacts(p.Facts, extraFacts...)
	p.Data, p.Actions = pinaxcloud.RedactedData(state), acts(actionName, actionCmd)
	return p
}
func backendS3PathStyle(endpoint string) bool {
	ep := strings.ToLower(strings.TrimSpace(endpoint))
	return ep != "" && !strings.Contains(ep, ".myqcloud.com") && !strings.Contains(ep, ".myqcloud.com.cn")
}

func (s *Service) CloudBackendSetS3(_ context.Context, req CloudBackendSetRequest) (domain.Projection, error) {
	return scVault("cloud.backend.set", req.VaultPath, true, func(root string) (domain.Projection, error) {
		bucket, region, wsID, devID := strings.TrimSpace(req.Bucket), strings.TrimSpace(req.Region), strings.TrimSpace(req.WorkspaceID), strings.TrimSpace(req.DeviceID)
		scGuard(bucket != "" && region != "" && wsID != "" && devID != "", "invalid_cloud_config", "s3 cloud backend configuration is incomplete", "Provide --bucket, --region, --workspace, and --device")
		prefix, profile, epURL := strings.Trim(strings.TrimSpace(req.Prefix), "/"), strings.TrimSpace(req.Profile), strings.TrimSpace(req.Endpoint)
		addrStyle, ok := map[string]string{"": "", "auto": "", "path": "path", "path-style": "path", "path_style": "path", "virtual": "virtual-hosted", "virtual-hosted": "virtual-hosted", "virtual_hosted": "virtual-hosted"}[strings.ToLower(strings.TrimSpace(req.AddressingStyle))]
		scGuard(ok, "invalid_cloud_config", "s3 addressing style is invalid", "Use --addressing-style auto, path, or virtual-hosted")
		pathStyle, ep, v := addrStyle == "path" || (addrStyle != "virtual-hosted" && backendS3PathStyle(epURL)), "s3://"+bucket+scPick(prefix != "", "/"+prefix, ""), url.Values{}
		for _, kv := range [][2]string{{"endpoint", epURL}, {"addressing_style", addrStyle}, {"region", region}, {"profile", profile}, {"path_style", scPick(pathStyle, "true", "")}} {
			if kv[1] != "" {
				v.Set(kv[0], kv[1])
			}
		}
		if enc := v.Encode(); enc != "" {
			ep += "?" + enc
		}
		secretRef, encRef := trimmedOr(req.SecretRef, scPick(profile != "", "profile://"+profile, "")), scVal(persistentEncryptionSecretRef(root, wsID, req.EncryptionSecretRef))
		state, err := pinaxcloud.Login(root, pinaxcloud.LoginRequest{Endpoint: ep, WorkspaceID: wsID, DeviceID: devID, SecretRef: secretRef, EncryptionSecretRef: encRef, BackendKind: "s3-direct", S3: &pinaxcloud.S3Config{Bucket: bucket, Prefix: prefix, Endpoint: epURL, Region: region, Profile: profile, AddressingStyle: addrStyle, PathStyle: pathStyle}})
		if err != nil {
			return cmdErrProj("cloud.backend.set", "invalid_cloud_config", err.Error(), "Use a supported cloud backend such as server, s3, or rclone")
		}
		proj := cloudStateProjection("cloud.backend.set", "S3 direct cloud backend configured.", state, "doctor", fmt.Sprintf("pinax cloud doctor --vault %s --json", shellQuote(root)), "backend_kind", "s3-direct", "bucket", bucket, "region", region, "prefix", prefix, "addressing_style", addrStyle, "path_style", boolFact(pathStyle), "credential_source", scPick(profile != "", "profile", ""))
		if w := weakEncryptionKeyWarning(state); w != nil {
			proj.Warnings = append(proj.Warnings, *w)
		}
		return proj, nil
	})
}
func persistentEncryptionSecretRef(root, workspaceID, requested string) (string, error) {
	if ref := strings.TrimSpace(requested); ref != "" {
		return ref, nil
	}
	if existing, err := pinaxcloud.Load(root); err == nil {
		if ref := trimmedOr(existing.Config.EncryptionSecretRef, strings.TrimSpace(existing.Config.SecretRef)); ref != "" {
			return ref, nil
		}
	}
	return pinaxprofile.EnsureStoredSecret("capsa-sync-" + trimmedOr(strings.Trim(strings.TrimSpace(workspaceID), " /\\"), "default"))
}
func (s *Service) CloudLogin(_ context.Context, req CloudLoginRequest) (domain.Projection, error) {
	return scVault("cloud.login", req.VaultPath, true, func(root string) (domain.Projection, error) {
		encRef := scVal(persistentEncryptionSecretRef(root, req.WorkspaceID, req.EncryptionSecretRef))
		state, err := pinaxcloud.Login(root, pinaxcloud.LoginRequest{Endpoint: req.Endpoint, WorkspaceID: req.WorkspaceID, DeviceID: req.DeviceID, SecretRef: req.SecretRef, EncryptionSecretRef: encRef})
		if err != nil {
			if msg := err.Error(); strings.Contains(msg, "unsupported remote scheme") || strings.Contains(msg, "invalid endpoint URI") || strings.Contains(msg, "endpoint URI must specify a scheme") {
				return cmdErrProj("cloud.login", "invalid_cloud_config", msg, "Use a supported scheme, such as s3:// or file://")
			}
			return cmdErrProj("cloud.login", "invalid_cloud_config", "cloud login configuration is incomplete", "Provide --endpoint, --workspace, --device, and --secret-ref")
		}
		return cloudStateProjection("cloud.login", "Cloud backend configured.", state, "status", fmt.Sprintf("pinax cloud status --vault %s --json", shellQuote(root))), nil
	})
}
func (s *Service) CloudStatus(_ context.Context, req CloudRequest) (domain.Projection, error) {
	return withVault("cloud.status", req.VaultPath, false, func(root string) (domain.Projection, error) {
		state, err := pinaxcloud.Load(root)
		if err != nil {
			return cloudStateErrorProjection("cloud.status", root, err)
		}
		return cloudStateProjection("cloud.status", "Cloud backend status read.", state, "doctor", fmt.Sprintf("pinax cloud doctor --vault %s --json", shellQuote(root))), nil
	})
}
func (s *Service) CloudLogout(_ context.Context, req CloudRequest) (domain.Projection, error) {
	return scVault("cloud.logout", req.VaultPath, false, func(root string) (domain.Projection, error) {
		if err := pinaxcloud.Logout(root); err != nil {
			return cloudStateErrorProjection("cloud.logout", root, err)
		}
		return cloudStateProjection("cloud.logout", "Cloud device session logged out.", scVal(pinaxcloud.Load(root)), "login", fmt.Sprintf("pinax capsa login --vault %s --endpoint <url> --workspace <id> --device <id> --secret-ref <ref>", shellQuote(root))), nil
	})
}
func (s *Service) CloudDoctor(_ context.Context, req CloudRequest) (domain.Projection, error) {
	return scVault("cloud.doctor", req.VaultPath, false, func(root string) (domain.Projection, error) {
		res := pinaxcloud.Doctor(root)
		scGuard(res.Configured, res.Code, res.Message, fmt.Sprintf("pinax capsa login --vault %s --endpoint <url> --workspace <id> --device <id> --secret-ref <ref>", shellQuote(root)))
		proj, _ := projWith("cloud.doctor", "Cloud backend diagnostics passed.", res, nil, acts("status", fmt.Sprintf("pinax cloud status --vault %s --json", shellQuote(root))), "configured", "true", "backend_kind", res.BackendKind, "auth_boundary", res.AuthBoundary, "server_audit", boolFact(res.ServerAudit), "endpoint", res.Endpoint, "workspace_id", res.Workspace, "device_id", res.DeviceID, "secret_ref_configured", "true")
		if st, err := pinaxcloud.Load(root); err == nil {
			curID := strings.TrimSpace(pinaxcloud.KeyID(pinaxcloud.EncryptionSecretRef(st.Config)))
			if stored, err := readCurrentSyncState(root); curID != "" && err == nil && strings.TrimSpace(stored.LastKeyID) != "" && stored.LastKeyID != curID {
				proj.Warnings = append(proj.Warnings, domain.ProjectionWarning{Code: "encryption_key_mismatch", Message: fmt.Sprintf("Current encryption key id %s does not match the key id %s used during the last sync", curID, stored.LastKeyID), Hint: "Restore the previous encryption secret or run pinax sync push --yes to re-encrypt with the current key"})
			}
		}
		return proj, nil
	})
}
func (s *Service) CapsaBackendSetS3(ctx context.Context, req CloudBackendSetRequest) (domain.Projection, error) {
	return capsaCloudProjection(s.CloudBackendSetS3(ctx, req))
}
func (s *Service) CapsaLogin(ctx context.Context, req CloudLoginRequest) (domain.Projection, error) {
	return capsaCloudProjection(s.CloudLogin(ctx, req))
}
func (s *Service) CapsaStatus(ctx context.Context, req CloudRequest) (domain.Projection, error) {
	return capsaCloudProjection(s.CloudStatus(ctx, req))
}
func (s *Service) CapsaLogout(ctx context.Context, req CloudRequest) (domain.Projection, error) {
	return capsaCloudProjection(s.CloudLogout(ctx, req))
}
func (s *Service) CapsaDoctor(ctx context.Context, req CloudRequest) (domain.Projection, error) {
	return capsaCloudProjection(s.CloudDoctor(ctx, req))
}
func capsaCloudProjection(proj domain.Projection, err error) (domain.Projection, error) {
	rewriteProjectionCommands(&proj, syncTargetCloud, syncTargetCapsa)
	if proj.Facts == nil {
		proj.Facts = map[string]string{}
	}
	proj.Facts["target"] = syncTargetCapsa
	addCapsaBridgeFacts(&proj, syncTargetCapsa)
	return proj, err
}
func cloudStateErrorProjection(command, root string, err error) (domain.Projection, error) {
	if pinaxcloud.IsNotConfigured(err) {
		return cmdErrProj(command, "cloud_not_configured", "Capsa backend is not configured", fmt.Sprintf("pinax capsa login --vault %s --endpoint <url> --workspace <id> --device <id> --secret-ref <ref>", shellQuote(root)))
	}
	return errProj(command, err)
}
func weakEncryptionKeyWarning(state pinaxcloud.State) *domain.ProjectionWarning {
	if ref := strings.TrimSpace(state.Config.SecretRef); strings.TrimSpace(state.Config.EncryptionSecretRef) != "" || ref == "" || strings.HasPrefix(ref, "env://") || strings.HasPrefix(ref, "keychain://") {
		return nil
	}
	return &domain.ProjectionWarning{Code: "weak_encryption_key", Message: "Encryption key derived from provider credential reference; set --encryption-secret-ref for a dedicated sync encryption key", Hint: "Set --encryption-secret-ref env://PINAX_SYNC_SECRET"}
}
func isCapsaSyncTarget(t string) bool {
	t = strings.TrimSpace(t)
	return t == "" || t == syncTargetCapsa || t == syncTargetCloud || t == syncTargetPinaxCloud
}
func syncOutputTarget(t string) string {
	t = strings.TrimSpace(t)
	return scPick(t == "" || t == syncTargetCapsa || t == syncTargetPinaxCloud, syncTargetCapsa, t)
}
func syncConfigCommand(t string) string {
	return scPick(syncOutputTarget(t) == syncTargetCloud, syncTargetCloud, syncTargetCapsa)
}
func addCapsaBridgeFacts(p *domain.Projection, requestedTarget string) {
	if p.Facts == nil {
		p.Facts = map[string]string{}
	}
	p.Facts["sync_platform"], p.Facts["state_dir"] = syncTargetCapsa, ".pinax/cloud"
	if t := strings.TrimSpace(requestedTarget); t == syncTargetCloud || t == syncTargetPinaxCloud {
		p.Facts["deprecated_alias"], p.Facts["legacy_target"] = "true", t
	}
}

var capsaSummaryPhrases = []string{"S3 direct cloud backend configured.", "Rclone direct cloud backend configured.", "Cloud backend configured.", "Cloud backend status read.", "Cloud device session logged out.", "Cloud backend diagnostics passed.", "s3 cloud backend configuration is incomplete", "rclone cloud backend configuration is incomplete", "cloud login configuration is incomplete"}

func rewriteProjectionCommands(p *domain.Projection, old, next string) {
	if old == next || old == "" || next == "" {
		return
	}
	rebrand := func(text string) string {
		for _, phrase := range capsaSummaryPhrases {
			text = strings.ReplaceAll(text, phrase, strings.ReplaceAll(strings.ReplaceAll(phrase, "Cloud", "Capsa"), "cloud", "Capsa"))
		}
		return text
	}
	repl := func(s string) string {
		return strings.ReplaceAll(strings.ReplaceAll(s, "pinax "+old, "pinax "+next), "--target "+old, "--target "+next)
	}
	p.Command, p.Summary = strings.Replace(p.Command, old+".", next+".", 1), rebrand(p.Summary)
	if p.Error != nil {
		p.Error.Message, p.Error.Hint = rebrand(p.Error.Message), repl(p.Error.Hint)
	}
	for i := range p.Actions {
		p.Actions[i].Command = repl(p.Actions[i].Command)
	}
}
