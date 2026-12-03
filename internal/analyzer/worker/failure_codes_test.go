package worker

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/acquisition"
)

func TestZipFailuresMapToDistinctSafeMessagesAndCodes(t *testing.T) {
	cases := []struct {
		err  error
		code string
	}{
		{acquisition.ErrInvalidArchive, "INVALID_ARCHIVE"},
		{engine.ErrZipSlipDetected, "UNSAFE_PATH"},
		{acquisition.ErrSandboxEscape, "UNSAFE_PATH"},
		{acquisition.ErrArchiveSymlinkRejected, "SYMLINK_NOT_PERMITTED"},
		{acquisition.ErrMaxFileCountExceeded, "TOO_MANY_FILES"},
		{acquisition.ErrMaxExtractedSizeExceeded, "EXTRACTED_TOO_LARGE"},
		{engine.ErrDecompressionRatioExceeded, "EXTRACTED_TOO_LARGE"},
		{acquisition.ErrNothingAnalyzable, "NOTHING_ANALYZABLE"},
		{context.DeadlineExceeded, "TIMED_OUT"},
	}
	seen := map[string]string{}
	for _, c := range cases {
		// Wrap with a path and internal detail that must never reach users.
		wrapped := fmt.Errorf("zip acquisition failed: %w: /tmp/secret-dir/evil/../../x.txt", c.err)
		msg := PublicFailureMessage(wrapped)
		if msg == "Repository analysis failed." {
			t.Errorf("%v fell through to the generic message", c.err)
		}
		if strings.Contains(msg, "/tmp") || strings.Contains(msg, "secret") {
			t.Errorf("message leaks internals: %q", msg)
		}
		if got := FailureCodeForMessage(SafeStoredFailureMessage(msg)); got != c.code {
			t.Errorf("%v: code %q, want %q", c.err, got, c.code)
		}
		seen[c.code] = msg
	}
	if PublicFailureMessage(fmt.Errorf("boom")) != "Repository analysis failed." || FailureCodeForMessage("x") != "ANALYSIS_FAILED" {
		t.Error("last-resort message/code changed")
	}
}

func buildZip(t *testing.T, build func(*zip.Writer)) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	build(zw)
	_ = zw.Close()
	p := filepath.Join(t.TempDir(), "in.zip")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPipelineReportsSpecificZipFailures(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("STORAGE_MODE", "local")
	t.Setenv("LOCAL_STORAGE_DIR", t.TempDir())
	cases := map[string]struct {
		build func(*zip.Writer)
		code  string
	}{
		"traversal": {func(z *zip.Writer) { w, _ := z.Create("../../evil.txt"); _, _ = w.Write([]byte("x")) }, "UNSAFE_PATH"},
		"symlink": {func(z *zip.Writer) {
			h := &zip.FileHeader{Name: "link"}
			h.SetMode(os.ModeSymlink | 0o777)
			w, _ := z.CreateHeader(h)
			_, _ = w.Write([]byte("/etc/passwd"))
		}, "SYMLINK_NOT_PERMITTED"},
		"dirs-only": {func(z *zip.Writer) { _, _ = z.Create("only/dir/") }, "NOTHING_ANALYZABLE"},
	}
	for name, c := range cases {
		path := buildZip(t, c.build)
		job := &AnalyzerJob{TaskID: "t-" + name, SessionID: "s-" + name, SourceType: engine.SourceTypeZip, StagedArchivePath: path}
		_, err := ExecutePipeline(context.Background(), job, t.TempDir(), nil)
		if err == nil {
			t.Fatalf("%s: expected failure", name)
		}
		if got := FailureCodeForMessage(PublicFailureMessage(err)); got != c.code {
			t.Errorf("%s: code %q, want %q (err=%v)", name, got, c.code, err)
		}
	}
}

func TestSafeRepositoryName(t *testing.T) {
	cases := map[string]string{
		"my-repo.zip": "my-repo",
		"owned/abc/repository_analyzer/x/my-repo.zip": "my-repo",
		"0391df11-2fdf-49c8-81d1-d45b98db4753":        "",
		"0391df11-2fdf-49c8-81d1-d45b98db4753.zip":    "",
		"":       "",
		"a\x00b": "ab",
	}
	for in, want := range cases {
		if got := SafeRepositoryName(in); got != want {
			t.Errorf("SafeRepositoryName(%q) = %q, want %q", in, got, want)
		}
	}
}
