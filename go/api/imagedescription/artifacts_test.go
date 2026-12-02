package imagedescription

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteArtifacts(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "photo.png")
	if err := os.WriteFile(source, []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "0", "42")
	files, err := WriteArtifacts(dir, source, "A room.\n\n中文\t描述。")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{files.Source, files.JSON, files.Markdown, files.Lines, files.Origin} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
	lines, _ := os.ReadFile(files.Lines)
	origin, _ := os.ReadFile(files.Origin)
	if string(lines) != string(origin) || len(strings.Split(strings.TrimSpace(string(lines)), "\n")) != 2 || !strings.Contains(string(lines), `中文\t描述。`) {
		t.Fatalf("bad lines %q", lines)
	}
	info, _ := os.Stat(files.Origin)
	if info.Mode().Perm()&0222 != 0 {
		t.Fatal("origin is writable")
	}
	if _, err := WriteArtifacts(dir, source, "replace"); err == nil {
		t.Fatal("overwrote existing record")
	}
}
