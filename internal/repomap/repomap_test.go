package repomap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMapOfAPlainFolder(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"README.md", "go.mod", "a.txt", "cmd/x/main.go", "internal/s/a.go", "internal/s/b.go", "internal/t/c.go",
		"node_modules/pkg/i.js", ".relayx/state.json"} {
		p := filepath.Join(root, filepath.FromSlash(f))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o644)
	}
	got := Map(root)
	for _, want := range []string{
		"7 files (go 4, md 1, mod 1, txt 1)",
		"./ README.md go.mod a.txt",
		"internal/ 3: s/ 2, t/ 1",
		"cmd/ 1: x/ 1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "node_modules") || strings.Contains(got, ".relayx") {
		t.Errorf("skipped folders listed\n%s", got)
	}
}

func TestMapOfAnEmptyFolder(t *testing.T) {
	if got := Map(t.TempDir()); !strings.Contains(got, "no files") {
		t.Errorf("got %q", got)
	}
}
