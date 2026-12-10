package imagedescription

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/chendingplano/shared/go/api/iconlib"
	"github.com/chendingplano/shared/go/api/loggerutil"
)

// writeChartAssets replaces SVG fences with portable Markdown image references.
// Coordinates stay as generated; no graph layout engine rearranges the drawing.
func writeChartAssets(dir, markdown, locale string) (string, error) {
	logger := loggerutil.CreateDefaultLogger("20261202-736")
	defer logger.Close()
	lines := strings.SplitAfter(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	var out strings.Builder
	count := 0
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if len(line) < 3 || (line[0] != '`' && line[0] != '~') {
			out.WriteString(lines[i])
			continue
		}
		n := 0
		for n < len(line) && line[n] == line[0] {
			n++
		}
		if n < 3 {
			out.WriteString(lines[i])
			continue
		}
		fenceType := strings.TrimSpace(line[n:])
		isSVG := strings.EqualFold(fenceType, "svg")
		isDiagram := strings.EqualFold(fenceType, "diagram")
		end := i + 1
		for end < len(lines) {
			closing := strings.TrimSpace(lines[end])
			if len(closing) >= n && strings.Trim(closing, string(line[0])) == "" {
				break
			}
			end++
		}
		if !isSVG && !isDiagram {
			// Leave other fenced code intact, including SVG/diagram examples inside it.
			if end < len(lines) {
				end++
			}
			out.WriteString(strings.Join(lines[i:end], ""))
			i = end - 1
			continue
		}
		if end == len(lines) {
			return "", fmt.Errorf("chart %d has an unclosed %s fence (MID-20261202-54)", count+1, fenceType)
		}
		rawBody := strings.Join(lines[i+1:end], "")
		if isDiagram {
			rendered, err := RenderDiagramSVG(rawBody)
			if err != nil {
				return "", fmt.Errorf("chart %d contains invalid diagram JSON: %w (MID-20261210-62)", count+1, err)
			}
			rawBody = rendered
		}
		svg, err := iconlib.SanitizeSVG(rawBody)
		if err != nil {
			return "", fmt.Errorf("chart %d contains invalid SVG: %w (MID-20261202-58)", count+1, err)
		}
		count++
		name := fmt.Sprintf("chart-%d%s.svg", count, locale)
		if err := os.MkdirAll(filepath.Join(dir, "charts"), 0755); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, "charts", name), []byte(svg), 0644); err != nil {
			return "", err
		}
		fmt.Fprintf(&out, "![Chart %d](charts/%s)\n", count, name)
		i = end
	}
	if count > 0 {
		logger.Info("chart assets written (MID-20261202-72)", "count", count, "locale", locale, "loc", "MID-20261202-72")
	}
	return out.String(), nil
}
