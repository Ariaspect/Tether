package files

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect/v2"

	"github.com/kheesu/tether/server/node/target"
)

func TestCopyTreeSingleFileAndOverwrite(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	dst := t.TempDir()

	// Create a text file and a binary file in src.
	if err := os.MkdirAll(filepath.Join(src, "paper"), 0o755); err != nil {
		t.Fatal(err)
	}
	tex := []byte("\\documentclass{article}\n\\begin{document}Hello\\end{document}\n")
	if err := os.WriteFile(filepath.Join(src, "paper", "main.tex"), tex, 0o644); err != nil {
		t.Fatal(err)
	}
	bin := []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x01, 0x02, 0xff}
	if err := os.WriteFile(filepath.Join(src, "fig.png"), bin, 0o644); err != nil {
		t.Fatal(err)
	}

	// Copy main.tex using default destination base name.
	res, err := CopyTree(ctx, src, "paper/main.tex", ctx, dst, DefaultTransferDest("paper/main.tex"), false)
	if err != nil {
		t.Fatalf("CopyTree main.tex: %v", err)
	}
	if res.Kind != TransferKindFile || res.DestPath != "main.tex" || res.FilesCopied != 1 || res.BytesCopied != int64(len(tex)) {
		t.Fatalf("unexpected result: %+v", res)
	}
	got, err := os.ReadFile(filepath.Join(dst, "main.tex"))
	if err != nil || !bytes.Equal(got, tex) {
		t.Fatalf("dst main.tex = %q, err=%v", got, err)
	}

	// Copying again without force must fail with FailedPrecondition.
	_, err = CopyTree(ctx, src, "paper/main.tex", ctx, dst, "main.tex", false)
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("expected FailedPrecondition on overwrite without force, got %v", err)
	}

	// Updating source and copying with force=true overwrites atomically.
	updated := []byte("\\documentclass{article}\n% v2\n")
	if err := os.WriteFile(filepath.Join(src, "paper", "main.tex"), updated, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = CopyTree(ctx, src, "paper/main.tex", ctx, dst, "main.tex", true)
	if err != nil {
		t.Fatalf("CopyTree with force: %v", err)
	}
	got, _ = os.ReadFile(filepath.Join(dst, "main.tex"))
	if !bytes.Equal(got, updated) {
		t.Fatalf("dst main.tex after force = %q, want %q", got, updated)
	}

	// Copying a binary file into an existing directory places it inside that dir.
	if err := os.MkdirAll(filepath.Join(dst, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err = CopyTree(ctx, src, "fig.png", ctx, dst, "assets", false)
	if err != nil {
		t.Fatalf("CopyTree fig.png into existing dir: %v", err)
	}
	if res.DestPath != "assets/fig.png" {
		t.Fatalf("DestPath = %q, want assets/fig.png", res.DestPath)
	}
	gotBin, err := os.ReadFile(filepath.Join(dst, "assets", "fig.png"))
	if err != nil || !bytes.Equal(gotBin, bin) {
		t.Fatalf("binary mismatch: got %x, err=%v", gotBin, err)
	}
}

func TestCopyTreeDirectorySkipsGitAndPreservesStructure(t *testing.T) {
	ctx := context.Background()
	src := t.TempDir()
	dst := t.TempDir()

	// Populate nested directory, empty subdir, and a .git dir that must be skipped.
	for _, d := range []string{
		"bundle/sub",
		"bundle/empty",
		"bundle/.git/objects",
	} {
		if err := os.MkdirAll(filepath.Join(src, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(src, "bundle", "a.tex"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "bundle", "sub", "b.bib"), []byte("beta"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "bundle", ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := CopyTree(ctx, src, "bundle", ctx, dst, "imported", false)
	if err != nil {
		t.Fatalf("CopyTree dir: %v", err)
	}
	if res.Kind != TransferKindDir || res.DestPath != "imported" || res.FilesCopied != 2 || res.BytesCopied != 9 {
		t.Fatalf("unexpected dir transfer result: %+v", res)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "imported", "a.tex")); err != nil || string(b) != "alpha" {
		t.Fatalf("a.tex = %q, err=%v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "imported", "sub", "b.bib")); err != nil || string(b) != "beta" {
		t.Fatalf("sub/b.bib = %q, err=%v", b, err)
	}
	if info, err := os.Stat(filepath.Join(dst, "imported", "empty")); err != nil || !info.IsDir() {
		t.Fatalf("empty dir not preserved: info=%v err=%v", info, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "imported", ".git")); !os.IsNotExist(err) {
		t.Fatalf(".git should have been skipped, stat err=%v", err)
	}

	// Path traversal must be rejected.
	if _, err := CopyTree(ctx, src, "../escape", ctx, dst, "x", false); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("expected InvalidArgument for source escape, got %v", err)
	}
	if _, err := CopyTree(ctx, src, "bundle", ctx, dst, "../escape", false); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("expected InvalidArgument for dest escape, got %v", err)
	}
}

func TestTransferHTTPHandlers(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "notes.tex"), []byte("section 1"), 0o644); err != nil {
		t.Fatal(err)
	}

	exportH := ExportTransferHandler(func(ws, _ string) (target.Target, string, error) {
		return target.Local{}, src, nil
	})
	importH := ImportTransferHandler(func(ws, _ string) (target.Target, string, error) {
		return target.Local{}, dst, nil
	}, nil)

	expReq := httptest.NewRequest(http.MethodGet, "/internal/transfer/export?workspace=workspaces/a&path=notes.tex", nil)
	expRec := httptest.NewRecorder()
	exportH.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK {
		t.Fatalf("export status=%d body=%s", expRec.Code, expRec.Body.String())
	}
	kind := expRec.Header().Get(HeaderTransferKind)
	if kind != string(TransferKindFile) {
		t.Fatalf("HeaderTransferKind = %q, want file", kind)
	}

	impReq := httptest.NewRequest(http.MethodPost, "/internal/transfer/import?workspace=workspaces/b&dest=copied.tex&kind="+kind, expRec.Body)
	impRec := httptest.NewRecorder()
	importH.ServeHTTP(impRec, impReq)
	if impRec.Code != http.StatusOK {
		t.Fatalf("import status=%d body=%s", impRec.Code, impRec.Body.String())
	}
	var out TransferResult
	if err := json.Unmarshal(impRec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.DestPath != "copied.tex" || out.FilesCopied != 1 {
		t.Fatalf("unexpected import response: %+v", out)
	}
	got, err := os.ReadFile(filepath.Join(dst, "copied.tex"))
	if err != nil || string(got) != "section 1" {
		t.Fatalf("copied.tex = %q, err=%v", got, err)
	}
}
