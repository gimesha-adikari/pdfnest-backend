package content

import (
	"os"
	"strings"
	"testing"

	"pdfnest-backend/internal/contentfix"
)

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSeedStaysInSyncWithContentfix(t *testing.T) {
	// The seed source is the single place these strings live for fresh DBs;
	// contentfix must write exactly the same text for existing ones.
	src := mustRead(t, "site_content_seed.go")
	for _, s := range []string{
		contentfix.NewHomeFeature3Description, contentfix.NewSubscribeSecurityTitle,
		contentfix.NewSubscribeSecurityTags, contentfix.NewSubscribeFAQFilesStored,
		contentfix.NewAboutSecurityDesc, contentfix.NewAboutStat,
	} {
		if !strings.Contains(src, strings.ReplaceAll(s, `"`, `\"`)) && !strings.Contains(src, s) {
			t.Fatalf("seed does not contain contentfix text: %q", s)
		}
	}
	for _, risky := range []string{"100% Privacy First", `"100%"`, "automatically removed after processing", "never stored permanently", "completely private", "No permanent storage", "automatically deleted after processing"} {
		if strings.Contains(src, risky) {
			t.Fatalf("seed still contains risky claim %q", risky)
		}
	}
}
