package assets

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yeisme/pinax/internal/identity"
)

func writePNG(t *testing.T, path string, w, h int) {
	t.Helper()
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func TestAddRegisterFindVerifyAndObjectID(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	src := filepath.Join(t.TempDir(), "pic.png")
	writePNG(t, src, 4, 3)

	if a, err := Add(root, src); err != nil || a.Width != 4 || a.Height != 3 || a.Path != "assets/pic.png" || identity.Classify(a.ObjectID) != identity.IDClassCanonical {
		t.Fatalf("Add=%#v %v", a, err)
	} else if f, err := Find(root, a.ID); err != nil || f.Path != a.Path {
		t.Fatalf("Find=%#v %v", f, err)
	}
	if a2, err := Add(root, src); err != nil || a2.Path != "assets/pic-2.png" {
		t.Fatalf("dup Add=%#v %v", a2, err)
	}
	// Register inside vault preserves ObjectID on re-register.
	inside := filepath.Join(root, "attachments", "doc.txt")
	_ = os.MkdirAll(filepath.Dir(inside), 0o755)
	_ = os.WriteFile(inside, []byte("v1"), 0o644)
	r1, err := AddWithOptions(root, inside, AddOptions{Mode: AddModeRegister})
	if err != nil || r1.Path != "attachments/doc.txt" {
		t.Fatalf("register=%#v err=%v", r1, err)
	}
	r2, err := AddWithOptions(root, inside, AddOptions{Mode: AddModeRegister})
	if err != nil || r2.ObjectID != r1.ObjectID {
		t.Fatalf("re-register objectID changed: %q vs %q err=%v", r2.ObjectID, r1.ObjectID, err)
	}
	if _, err := AddWithOptions(root, src, AddOptions{Mode: AddModeRegister}); err == nil {
		t.Fatal("register outside vault should fail")
	}
	// Verify detects verified, changed, missing, and unmanaged.
	_ = os.WriteFile(filepath.Join(root, "assets", "unmanaged.txt"), []byte("u"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "assets", "pic-2.png"), []byte("mutated"), 0o644)
	_ = os.Remove(inside)
	vr, err := Verify(root)
	if err != nil || vr.Verified != 1 || vr.Changed != 1 || vr.Missing != 1 || vr.Unmanaged != 1 {
		t.Fatalf("Verify=%#v err=%v", vr, err)
	}
	if err := Validate(Manifest{Assets: []Asset{{ID: "a", Path: "../escape", SHA256: "x"}}}); err == nil {
		t.Fatal("unsafe manifest path should fail")
	}
}

func TestPlacementAndDisplayStyles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "attachments", "note_a"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "attachments", "note_a", "d.png"), []byte("x"), 0o644)
	for _, tc := range []struct {
		policy AttachmentPlacementPolicy
		want   string
	}{
		{AttachmentPlacementPerNote, "attachments/note_a/d-2.png"},
		{AttachmentPlacementVaultFolder, "attachments/d.png"},
		{AttachmentPlacementNoteFolder, "notes/p/assets/d.png"},
	} {
		got, err := PlaceAttachment(AttachmentPlacementRequest{Root: root, NoteID: "note_a", NotePath: "notes/p/a.md", Filename: "d.png", Policy: tc.policy})
		if err != nil || got != tc.want {
			t.Fatalf("policy %s: got=%q want=%q err=%v", tc.policy, got, tc.want, err)
		}
	}
	if _, err := PlaceAttachment(AttachmentPlacementRequest{Root: root, NotePath: "../a.md", Filename: "d.png", Policy: AttachmentPlacementNoteFolder}); err == nil {
		t.Fatal("unsafe note path should fail")
	}
	ap, np := "attachments/note_a/d.png", "notes/p/a.md"
	for _, tc := range []struct {
		style PathDisplayStyle
		want  string
	}{
		{PathStyleVaultRelative, ap},
		{PathStyleNoteRelative, "../../attachments/note_a/d.png"},
		{PathStyleMarkdown, "![d.png](../../attachments/note_a/d.png)"},
		{PathStyleWiki, "![[attachments/note_a/d.png]]"},
	} {
		got, err := DisplayPath(PathDisplayRequest{Root: root, AssetPath: ap, ContextNotePath: np, MediaType: "image/png", Style: tc.style})
		if err != nil || got != tc.want {
			t.Fatalf("style %s: got=%q want=%q err=%v", tc.style, got, tc.want, err)
		}
	}
	if abs, err := DisplayPath(PathDisplayRequest{Root: root, AssetPath: ap, Style: PathStyleAbsolute}); err != nil || !strings.HasSuffix(filepath.ToSlash(abs), ap) {
		t.Fatalf("abs=%q err=%v", abs, err)
	}
	if _, err := DisplayPath(PathDisplayRequest{Root: root, AssetPath: ap, Style: PathStyleNoteRelative}); err == nil {
		t.Fatal("note-relative without context should fail")
	}
}

func TestExtractLinksAndEmbeddedPreview(t *testing.T) {
	t.Parallel()
	body := "![D](../assets/diagram.png)\n[S](attachments/spec.pdf)\n![[media/demo.mp4|demo]]\n[[assets/My%20File.pdf]]\n[Plan](plan.md)\n[Ext](https://example.com/a.png)\n![Sec](../../secret.png)\n"
	links := ExtractLinks(LinkExtractionRequest{SourcePath: "notes/note.md", Body: body})
	if len(links) != 4 || links[0].AssetPath != "assets/diagram.png" || links[1].AssetPath != "attachments/spec.pdf" || links[2].AssetPath != "notes/media/demo.mp4" || links[3].AssetPath != "assets/My File.pdf" {
		t.Fatalf("links=%#v", links)
	}
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "notes"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "notes", "spec.md"), []byte("# Spec\n\n![[root.md]]"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "notes", "t.txt"), []byte("abcdef"), 0o644)
	r1, err := RenderEmbeddedPreview(RenderPreviewRequest{Root: root, SourcePath: "notes/root.md", Body: "# Root\n![[spec.md]]", Mode: "markdown", MaxDepth: 2, MaxBytes: 4096})
	if err != nil || !strings.Contains(r1.Body, "# Spec") || !strings.Contains(r1.Body, "attachment_embed_cycle") {
		t.Fatalf("md preview=%#v err=%v", r1, err)
	}
	r2, err := RenderEmbeddedPreview(RenderPreviewRequest{Root: root, SourcePath: "notes/root.md", Body: "![[t.txt]]\n![[d.png]]", Mode: "text", MaxDepth: 1, MaxBytes: 3})
	if err != nil || !strings.Contains(r2.Body, "abc") || strings.Contains(r2.Body, "def") || len(r2.EmbeddedAssets) != 2 || !r2.EmbeddedAssets[0].Truncated || r2.EmbeddedAssets[1].Status != "placeholder" {
		t.Fatalf("text preview=%#v err=%v", r2, err)
	}
}
