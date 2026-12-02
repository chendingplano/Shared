package iconlib

import (
	"strings"
	"testing"
)

func TestSanitizeStripsScriptAndHandlers(t *testing.T) {
	in := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" onload="x()">
<script>alert(1)</script><path d="M0 0h24" onclick="y()" fill="url(http://evil/x)"/>
<foreignObject><div>hi</div></foreignObject><circle cx="1" cy="1" r="1"/></svg>`
	got, err := SanitizeSVG(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"script", "alert", "onload", "onclick", "foreignObject", "evil", "<div"} {
		if strings.Contains(got, bad) {
			t.Errorf("output still contains %q: %s", bad, got)
		}
	}
	for _, good := range []string{`viewBox="0 0 24 24"`, `d="M0 0h24"`, "<circle"} {
		if !strings.Contains(got, good) {
			t.Errorf("output lost %q: %s", good, got)
		}
	}
}

func TestSanitizeRejectsNonSVG(t *testing.T) {
	if _, err := SanitizeSVG(`<html></html>`); err == nil {
		t.Fatal("expected error for non-svg root")
	}
	if _, err := SanitizeSVG(`not xml`); err == nil {
		t.Fatal("expected error for non-xml")
	}
}

func TestSanitizeKeepsLucideIcon(t *testing.T) {
	in := `<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 12a9 9 0 0 1 9-9"/></svg>`
	got, err := SanitizeSVG(in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `xmlns="http://www.w3.org/2000/svg"`) {
		t.Fatalf("root lost xmlns: %s", got)
	}
	if !strings.Contains(got, `stroke="currentColor"`) || !strings.Contains(got, "<path") {
		t.Fatalf("lost content: %s", got)
	}
}

func TestSanitizeKeepsChartLabelsAndArrowheads(t *testing.T) {
	in := `<svg viewBox="0 0 400 800"><defs><marker id="arrow" markerWidth="6" markerHeight="6" refX="5" refY="3" orient="auto"><path d="M0 0 L6 3 L0 6 Z"/></marker></defs><text x="100" y="90" font-size="16" text-anchor="middle"><tspan dy="20">审核</tspan></text><path d="M100 100 V200" marker-end="url(#arrow)"/></svg>`
	got, err := SanitizeSVG(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"<marker", `markerWidth="6"`, `refX="5"`, `orient="auto"`, "<text", "<tspan", "审核", `dy="20"`, `font-size="16"`, `text-anchor="middle"`, `marker-end="url(#arrow)"`} {
		if !strings.Contains(got, fragment) {
			t.Errorf("lost %s in %s", fragment, got)
		}
	}
}

func TestSanitizeBlocksNonlocalResources(t *testing.T) {
	for _, value := range []string{`url(assets/paint.svg#x)`, `url(&#10;https://example.test/x)`, `url(&#9;data:image/svg+xml,x)`, `url( /paint.svg#x)`, `u\72l(relative.svg)`} {
		got, err := SanitizeSVG(`<svg><rect fill="` + value + `"/></svg>`)
		if err != nil || strings.Contains(got, "fill=") {
			t.Errorf("external resource survived: %q: %s %v", value, got, err)
		}
	}
}

func TestSanitizeRejectsMultipleRootsAndTrailingText(t *testing.T) {
	for _, input := range []string{`<svg/><svg/>`, `<svg/><rect/>`, `<svg/>trailing`} {
		if _, err := SanitizeSVG(input); err == nil {
			t.Errorf("accepted invalid SVG document: %s", input)
		}
	}
}
