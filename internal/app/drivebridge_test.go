package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeDrivebridge struct{ statePath, logPath string }

const fakeDrivebridgeScript = `#!/usr/bin/env python3
import json, os, shutil, sys
args = sys.argv[1:]
if args and args[0] == "--json": args = args[1:]
sp, lp = os.environ.get("FAKE_DRIVEBRIDGE_STATE", ""), os.environ.get("FAKE_DRIVEBRIDGE_LOG", "")
if lp:
    with open(lp, "a") as fh: fh.write(" ".join(args) + "\n")
state = json.load(open(sp)) if sp and os.path.exists(sp) else {}
def emit(cmd, summary, data, status="success", code="", msg=""):
    out = {"spec_version": "1.0", "mode": "json", "command": cmd, "status": status, "summary": summary if status == "success" else msg}
    if data is not None: out["data"] = data
    if status != "success": out["error"] = {"code": code or "fake_error", "message": msg}
    print(json.dumps(out)); sys.exit(0 if status == "success" else 1)
def flags(argv):
    out, i = {}, 0
    while i < len(argv):
        if argv[i].startswith("--"):
            if i + 1 < len(argv) and not argv[i + 1].startswith("--"): out[argv[i][2:]] = argv[i + 1]; i += 2; continue
            out[argv[i][2:]] = "true"
        i += 1
    return out
k2 = " ".join(args[:2])
if k2 in state.get("fail", {}):
    s = state["fail"][k2]; emit(k2.replace(" ", "."), None, None, "failed", s.get("code", "fake_error"), s.get("message", "fake failure"))
if args[:2] == ["storage", "adopt"]:
    f = flags(args[2:])
    if len(args) > 2 and args[2] == "status":
        a = state.get("adopts", []); emit("storage.adopt.status", f"{len(a)} adopt(s).", {"count": len(a), "adopts": a})
    kind, space, loc = f.get("kind", ""), f.get("space", ""), f.get("root", "") or f.get("remote-path", "")
    emit("storage.adopt", f"Adopted {kind} {loc} as space {space}; copied=false.", {"consumer": f.get("consumer", ""), "kind": kind, "space": space, "location": loc, "copied": False})
if args[:2] == ["storage", "unadopt"]:
    emit("storage.unadopt", None, None, "failed", "unknown_command", 'unknown command "unadopt"')
if args[:2] == ["space", "list"]:
    s = state.get("spaces", []); emit("space.list", f"{len(s)} space(s).", {"count": len(s), "spaces": s})
if args[:1] == ["ls"]:
    space = flags(args[1:]).get("space", "")
    rows = [{"ref": x["ref"], "space_id": space, "name": x["name"], "dir": x.get("dir", ""), "version": x["version"], "sha256": x.get("sha256", ""), "size_bytes": x.get("size", 0), "is_directory": bool(x.get("dir_only", False))} for x in state.get("files", []) if x.get("space") == space]
    emit("ls", f"{len(rows)} file(s).", {"count": len(rows), "files": rows})
if args[:1] == ["stat"]:
    ref = flags(args[1:]).get("ref", "")
    x = next((y for y in state.get("files", []) if y["ref"] == ref), None)
    if x is None: emit("stat", None, None, "failed", "not_found", "not found: " + ref)
    cur = {**x, **state.get("stat_bump", {}).get(ref, {})}
    emit("stat", cur["name"], {"ref": ref, "space_id": cur.get("space", ""), "version": cur["version"], "name": cur["name"], "size_bytes": cur.get("size", 0), "sha256": cur.get("sha256", "")})
if args[:1] == ["download"]:
    f = flags(args[1:]); ref, outp = f.get("ref", ""), f.get("out", "")
    x = next((y for y in state.get("files", []) if y["ref"] == ref), None)
    if x is None: emit("download", None, None, "failed", "not_found", "not found: " + ref)
    os.makedirs(os.path.dirname(outp) or ".", exist_ok=True)
    if ref in state.get("partial_download", {}):
        d = open(x["path"], "rb").read(); open(outp, "wb").write(d[:len(d)//2])
        emit("download", None, None, "failed", "interrupted", "interrupted " + ref)
    shutil.copyfile(x["path"], outp)
    emit("download", "Downloaded.", {"id": "op-fake", "status": "completed", "file_ref": ref})
emit(" ".join(args), None, None, "failed", "unknown_command", "unimplemented: " + " ".join(args))
`

func newFakeDrivebridge(t *testing.T) *fakeDrivebridge {
	t.Helper()
	binDir := t.TempDir()
	statePath, logPath := filepath.Join(binDir, "state.json"), filepath.Join(binDir, "calls.log")
	newTC(t).ok(os.WriteFile(filepath.Join(binDir, "drivebridge"), []byte(fakeDrivebridgeScript), 0o755))
	writeFile(t, statePath, "{}")
	t.Setenv("FAKE_DRIVEBRIDGE_STATE", statePath)
	t.Setenv("FAKE_DRIVEBRIDGE_LOG", logPath)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return &fakeDrivebridge{statePath: statePath, logPath: logPath}
}

func (f *fakeDrivebridge) setState(t *testing.T, state map[string]any) {
	t.Helper()
	b, err := json.Marshal(state)
	newTC(t).ok(err)
	writeFile(t, f.statePath, string(b))
}

func (f *fakeDrivebridge) calls(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(f.logPath)
	if os.IsNotExist(err) {
		return ""
	}
	newTC(t).ok(err)
	return string(b)
}

func testFileSHA(t *testing.T, path string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(readFile(t, path)))
	return hex.EncodeToString(sum[:])
}

func TestParseDrivebridgeRefAndSpaceValidation(t *testing.T) {
	t.Parallel()
	tc, svc := newTC(t), NewService()
	for _, c := range []struct {
		raw    string
		ok     bool
		sp, id string
		ver    string
	}{
		{"drivebridge://pinax-vault/file_1@v1", true, "pinax-vault", "file_1", "v1"},
		{"https://example.com/a@b", false, "", "", ""},
		{"drivebridge://pinax-vault/file_1", false, "", "", ""},
		{"drivebridge://-bad/file_1@v1", false, "", "", ""},
		{"drivebridge://pinax-vault/../evil@v1", false, "", "", ""},
	} {
		sp, fid, ver, err := ParseDrivebridgeRef(c.raw)
		if c.ok {
			tc.want(err == nil && sp == c.sp && fid == c.id && ver == c.ver, "%q => (%q,%q,%q,%v)", c.raw, sp, fid, ver, err)
		} else {
			tc.errCode(err, "invalid_drivebridge_ref")
		}
	}
	tc.fail("invalid_drivebridge_space")(svc.AttachDrivebridge(context.Background(), DrivebridgeAttachRequest{VaultPath: newTestVault(t, svc), Space: "--evil"}))
}

func TestDrivebridgeAttachHydrateAndAssetConsume(t *testing.T) {
	// Sequential: mutates PATH via t.Setenv for fake drivebridge binary.
	ctx, svc := context.Background(), NewService()

	t.Run("not_installed_and_local_zero_copy", func(t *testing.T) {
		tc := newTC(t)
		origPath := os.Getenv("PATH")
		t.Setenv("PATH", t.TempDir())
		r0 := newTestVault(t, svc)
		tc.proj(svc.StorageStatus(ctx, VaultRequest{VaultPath: r0}))
		tc.fail("drivebridge_not_installed")(svc.AttachDrivebridge(ctx, DrivebridgeAttachRequest{VaultPath: r0, Space: "sp1"}))

		t.Setenv("PATH", origPath)
		fake := newFakeDrivebridge(t)
		root := newTestVault(t, svc)
		tc.proj(svc.SetLocalStorage(ctx, StorageRequest{VaultPath: root, Root: root}))
		before := readFile(t, filepath.Join(root, ".pinax", "storage.json"))
		tc.check("copied", "false", "drivebridge_content_mode", "adopt_local")(svc.AttachDrivebridge(ctx, DrivebridgeAttachRequest{VaultPath: root, Space: "pinax-vault"}))
		tc.want(readFile(t, filepath.Join(root, ".pinax", "storage.json")) == before, "storage.json modified")
		tc.has(fake.calls(t), "storage adopt --kind local --consumer pinax --space pinax-vault --root ")
		tc.fail("drivebridge_already_attached")(svc.AttachDrivebridge(ctx, DrivebridgeAttachRequest{VaultPath: root, Space: "other-space"}))
		tc.check("drivebridge_attached", "false")(svc.DetachDrivebridge(ctx, DrivebridgeDetachRequest{VaultPath: root}))
		tc.want(!fileExistsApp(filepath.Join(root, ".pinax", "drivebridge-attach.yaml")), "attach file remained")
	})

	t.Run("s3_mismatch_working_copy_hydrate_and_consume", func(t *testing.T) {
		tc, fake := newTC(t), newFakeDrivebridge(t)
		root := newTestVault(t, svc)
		tc.proj(svc.SetS3Storage(ctx, StorageRequest{VaultPath: root, Bucket: "notes", Region: "us-east-1", Prefix: "pinax/"}))
		fake.setState(t, map[string]any{
			"adopts": []map[string]any{{"consumer": "pinax", "kind": "s3", "space": "sp-mismatch", "location": "notes/other"}, {"consumer": "pinax", "kind": "onedrive", "space": "sp-od", "location": "od:/notes"}},
			"spaces": []map[string]any{{"id": "sp-od", "backend": "onedrive"}},
		})
		tc.fail("drivebridge_location_mismatch")(svc.AttachDrivebridge(ctx, DrivebridgeAttachRequest{VaultPath: root, Space: "sp-mismatch"}))
		tc.fail("drivebridge_working_copy_opt_in_required")(svc.AttachDrivebridge(ctx, DrivebridgeAttachRequest{VaultPath: root, Space: "sp-od"}))
		tc.check("drivebridge_content_mode", drivebridgeContentModeProviderPlaintext)(svc.BindWorkingCopy(ctx, DrivebridgeBindWorkingCopyRequest{VaultPath: root, Provider: "onedrive", Space: "sp-od"}))
		tc.check("drivebridge_attached", "true", "drivebridge_location_match", "true")(svc.StorageDoctor(ctx, VaultRequest{VaultPath: root}))

		// Hydrate S3 filtering & conflict preservation
		r2 := newTestVault(t, svc)
		tc.proj(svc.SetS3Storage(ctx, StorageRequest{VaultPath: r2, Bucket: "notes", Region: "us-east-1", Prefix: "vault"}))
		tc.proj(svc.AttachDrivebridge(ctx, DrivebridgeAttachRequest{VaultPath: r2, Space: "sp-s3"}))
		srcDir := t.TempDir()
		noteSrc, conflictSrc := filepath.Join(srcDir, "a.md"), filepath.Join(srcDir, "c.md")
		writeFile(t, noteSrc, noteMD("note_a", "A", "tags: []", "# A\n"))
		writeFile(t, conflictSrc, "remote body\n")
		writeFile(t, filepath.Join(r2, "notes", "c.md"), "local edit\n")
		shaUpper := strings.ToUpper(testFileSHA(t, noteSrc))
		fake.setState(t, map[string]any{"files": []map[string]any{
			{"space": "sp-s3", "ref": "f1", "dir": "notes", "name": "a.md", "version": "v1", "sha256": shaUpper, "path": noteSrc},
			{"space": "sp-s3", "ref": "f2", "dir": "../outside", "name": "evil.md", "version": "v1", "sha256": shaUpper, "path": noteSrc},
			{"space": "sp-s3", "ref": "f3", "dir": ".pinax", "name": "config.yaml", "version": "v1", "sha256": shaUpper, "path": noteSrc},
			{"space": "sp-s3", "ref": "f4", "dir": "notes", "name": "unverified.md", "version": "v1", "sha256": "", "path": noteSrc},
			{"space": "sp-s3", "ref": "f5", "dir": "notes", "name": "c.md", "version": "v1", "sha256": testFileSHA(t, conflictSrc), "path": conflictSrc},
		}})
		tc.check("files_downloaded", "1", "unsafe_paths_skipped", "1", "protected_skipped", "1", "unverified_skipped", "1", "files_conflict", "1")(svc.StorageHydrate(ctx, DrivebridgeHydrateRequest{VaultPath: r2}))
		tc.want(readFile(t, filepath.Join(r2, "notes", "c.md")) == "local edit\n", "local edit overwritten")

		// Asset register, consume, version drift, unreadable attach
		r3 := newTestVault(t, svc)
		tc.proj(svc.SetLocalStorage(ctx, StorageRequest{VaultPath: r3, Root: r3}))
		tc.proj(svc.AttachDrivebridge(ctx, DrivebridgeAttachRequest{VaultPath: r3, Space: "sp-local"}))
		assetSrc := filepath.Join(r3, "assets", "spec.txt")
		writeFile(t, assetSrc, "hello asset\n")
		sha := testFileSHA(t, assetSrc)
		assetID := tc.proj(svc.AssetAdd(ctx, AssetRequest{VaultPath: r3, Source: assetSrc, Register: true, DrivebridgeRef: "drivebridge://sp-local/file_1@v1"})).Facts["asset_id"]
		tc.proj(svc.IndexRefresh(ctx, IndexRefreshRequest{VaultPath: r3}))
		remoteCopy := filepath.Join(t.TempDir(), "spec.txt")
		writeFile(t, remoteCopy, "hello asset\n")
		fake.setState(t, map[string]any{"files": []map[string]any{{"space": "sp-local", "ref": "file_1", "dir": "assets", "name": "spec.txt", "version": "v1", "sha256": sha, "path": remoteCopy}}})
		_ = os.Remove(assetSrc)
		tc.check("landed", "true")(svc.ConsumeDrivebridgeAsset(ctx, AssetRequest{VaultPath: r3, Ref: assetID}))
		tc.want(readFile(t, assetSrc) == "hello asset\n", "asset content mismatch")
		fake.setState(t, map[string]any{"files": []map[string]any{{"space": "sp-local", "ref": "file_1", "dir": "assets", "name": "spec.txt", "version": "v1", "sha256": sha, "path": remoteCopy}}, "stat_bump": map[string]any{"file_1": map[string]any{"version": "v2"}}})
		tc.fail("file_version_changed")(svc.ConsumeDrivebridgeAsset(ctx, AssetRequest{VaultPath: r3, Ref: assetID}))
		writeFile(t, filepath.Join(r3, ".pinax", "drivebridge-attach.yaml"), ":\n  - [bad yaml")
		tc.fail("drivebridge_attach_unreadable")(svc.ConsumeDrivebridgeAsset(ctx, AssetRequest{VaultPath: r3, Ref: assetID}))
	})
}
