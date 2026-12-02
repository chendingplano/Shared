package imagedescription

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/chendingplano/shared/go/api/loggerutil"
)

// Artifacts identifies a description's parser-compatible files and source image.
type Artifacts struct{ Source, JSON, Markdown, ChineseMarkdown, Lines, Origin string }

// WriteLocalizedArtifacts writes English canonical artifacts and a separate Chinese Markdown file.
func WriteLocalizedArtifacts(dir, source, english, chinese string) (out Artifacts, err error) {
	if strings.TrimSpace(chinese) == "" {
		return out, fmt.Errorf("Chinese image description is empty (MID-20261202-19)")
	}
	out, err = WriteArtifacts(dir, source, english)
	if err != nil {
		return out, err
	}
	out.ChineseMarkdown = strings.TrimSuffix(out.Markdown, ".md") + ".zh-cn.md"
	chinese, err = writeChartAssets(dir, chinese, ".zh-cn")
	if err == nil {
		err = os.WriteFile(out.ChineseMarkdown, []byte(chinese+"\n"), 0644)
	}
	if err != nil {
		_ = os.RemoveAll(dir)
		return Artifacts{}, err
	}
	return out, nil
}

// WriteArtifacts creates artifacts in a new, caller-owned record directory.
// On failure it removes the directory; existing directories are never overwritten.
func WriteArtifacts(dir, source, description string) (out Artifacts, err error) {
	logger := loggerutil.CreateDefaultLogger("20261202-735")
	defer logger.Close()
	if strings.TrimSpace(description) == "" {
		return out, fmt.Errorf("image description is empty (MID-20261202-43)")
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return out, err
	}
	if err = os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
		return out, err
	}
	if err = os.Mkdir(dir, 0755); err != nil {
		return out, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()
	name := filepath.Base(source)
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	out = Artifacts{Source: filepath.Join(dir, name), JSON: filepath.Join(dir, stem+"_image.json"), Markdown: filepath.Join(dir, stem+".md"), Lines: filepath.Join(dir, stem+"_image.txt"), Origin: filepath.Join(dir, stem+"_image.origin")}
	description, err = writeChartAssets(dir, description, "")
	if err != nil {
		return out, err
	}
	// Match the canonical seven-column line format. Newlines and tabs must stay
	// escaped inside the content column so each source line remains one record.
	var lines strings.Builder
	var items []map[string]any
	for _, paragraph := range strings.Split(strings.ReplaceAll(description, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(paragraph) == "" {
			continue
		}
		items = append(items, map[string]any{"type": "text", "text": paragraph, "bbox": []int{0, 0, 0, 0}})
		content := strings.NewReplacer("\t", "\\t", "\r", "\\n").Replace(paragraph)
		fmt.Fprintf(&lines, "%d\t1\tparagraph\tunknown-font\t12\t[0, 0, 0, 0]\t%s\n", len(items), content)
	}
	raw, err := json.MarshalIndent(map[string]any{"pages": []any{map[string]any{"page_number": 1, "items": items}}}, "", "  ")
	if err != nil {
		return out, err
	}
	for _, file := range []struct {
		path string
		data []byte
		mode os.FileMode
	}{
		{out.Source, data, 0644}, {out.JSON, raw, 0644}, {out.Markdown, []byte(description + "\n"), 0644}, {out.Lines, []byte(lines.String()), 0644}, {out.Origin, []byte(lines.String()), 0444},
	} {
		if err = os.WriteFile(file.path, file.data, file.mode); err != nil {
			return out, err
		}
	}
	logger.Info("image artifacts written (MID-20261202-94)", "directory", dir, "loc", "MID-20261202-94")
	return out, nil
}
