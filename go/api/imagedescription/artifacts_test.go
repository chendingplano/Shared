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

func TestWriteLocalizedArtifacts(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "photo.png")
	if err := os.WriteFile(source, []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	files, err := WriteLocalizedArtifacts(filepath.Join(root, "record"), source, "English.", "中文。")
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{files.Markdown: "English.\n", files.ChineseMarkdown: "中文。\n"} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", path, got, err)
		}
	}
}

func TestWriteLocalizedChartArtifacts(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "photo.png")
	if err := os.WriteFile(source, []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	svg := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 400 800"><defs><marker id="arrow" markerWidth="6" markerHeight="6" refX="5" refY="3" orient="auto"><path d="M0 0 L6 3 L0 6 Z"/></marker></defs><rect x="0" y="0" width="400" height="800" fill="white"/><path d="M100 100 V200 H300" marker-end="url(#arrow)"/><text x="100" y="90" font-size="16" text-anchor="middle">集团分子公司</text><text x="300" y="90">集团法务</text></svg>`
	english := "# Document\n\n```svg\n" + svg + "\n```\n\nFigure 1.\n\n```svg\n" + svg + "\n```"
	chinese := "# 文档\n\n```svg\n" + strings.ReplaceAll(svg, "800", "900") + "\n```\n\n图 1。"
	files, err := WriteLocalizedArtifacts(filepath.Join(root, "record"), source, english, chinese)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string][]string{
		files.Markdown:        {"![Chart 1](charts/chart-1.svg)", "![Chart 2](charts/chart-2.svg)", "Figure 1."},
		files.ChineseMarkdown: {"![Chart 1](charts/chart-1.zh-cn.svg)", "图 1。"},
	} {
		got, err := os.ReadFile(path)
		if err != nil || strings.Contains(string(got), "```svg") {
			t.Fatalf("chart was not embedded: %s: %q %v", path, got, err)
		}
		for _, fragment := range want {
			if !strings.Contains(string(got), fragment) {
				t.Errorf("%s missing %s", path, fragment)
			}
		}
	}
	for name, height := range map[string]string{"chart-1.svg": "800", "chart-2.svg": "800", "chart-1.zh-cn.svg": "900"} {
		got, err := os.ReadFile(filepath.Join(root, "record", "charts", name))
		if err != nil {
			t.Fatal(err)
		}
		for _, fragment := range []string{`viewBox="0 0 400 ` + height + `"`, `d="M100 100 V200 H300"`, "集团分子公司", "集团法务", `<marker`, `marker-end="url(#arrow)"`} {
			if !strings.Contains(string(got), fragment) {
				t.Errorf("%s lost chart geometry or labels: %s", name, fragment)
			}
		}
	}
}

func TestChartArtifactFailureRemovesRecord(t *testing.T) {
	for _, content := range []string{"```svg\n<svg>", "```svg\n<svg><text></svg>\n```", "```svg\n<html/>\n```"} {
		root := t.TempDir()
		source := filepath.Join(root, "photo.png")
		if err := os.WriteFile(source, []byte("image"), 0600); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(root, "record")
		if _, err := WriteLocalizedArtifacts(dir, source, "English.", content); err == nil {
			t.Errorf("accepted invalid chart: %s", content)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("failed chart left record directory: %v", err)
		}
	}
}

func TestChartAssetsSanitizedAndOtherCodePreserved(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "photo.png")
	if err := os.WriteFile(source, []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	literal := "````markdown\n```svg\n<svg/>\n```\n````\n"
	unsafe := "~~~svg\n<svg viewBox=\"0 0 200 400\" onload=\"alert(1)\"><script>alert(2)</script><foreignObject><div>unsafe</div></foreignObject><image href=\"https://example.test/remote.png\"/><text x=\"20\" y=\"30\">Review</text></svg>\n~~~\n"
	files, err := WriteArtifacts(filepath.Join(root, "record"), source, literal+unsafe)
	if err != nil {
		t.Fatal(err)
	}
	md, _ := os.ReadFile(files.Markdown)
	if !strings.HasPrefix(string(md), literal) || !strings.Contains(string(md), "![Chart 1](charts/chart-1.svg)") {
		t.Fatalf("literal code changed or chart not embedded: %s", md)
	}
	svg, err := os.ReadFile(filepath.Join(root, "record", "charts", "chart-1.svg"))
	if err != nil || !strings.Contains(string(svg), ">Review</text>") {
		t.Fatalf("drawing lost: %s %v", svg, err)
	}
	for _, forbidden := range []string{"onload", "script", "foreignObject", "<image", "https://example.test"} {
		if strings.Contains(string(svg), forbidden) {
			t.Errorf("unsafe content remained: %s", forbidden)
		}
	}
}
