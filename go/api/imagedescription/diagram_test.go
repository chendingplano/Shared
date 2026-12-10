package imagedescription

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderDiagramSVGSwimlaneFlowchart(t *testing.T) {
	spec := `{
  "title": "采购合同",
  "orientation": "vertical",
  "lanes": ["集团分子公司", "集团法务"],
  "nodes": [
    {"id": "n1", "lane": 0, "row": 0, "shape": "terminal", "label": "采购发起采购合同"},
    {"id": "n2", "lane": 0, "row": 1, "shape": "decision", "label": "采购部门领导审核"},
    {"id": "n3", "lane": 0, "row": 2, "shape": "decision", "label": "采购单位领导审核"},
    {"id": "n4", "lane": 1, "row": 2, "shape": "process", "label": "法务初审专员进行法务初审"},
    {"id": "n5", "lane": 1, "row": 3, "shape": "process", "label": "法务复审专员进行法务复审"},
    {"id": "n6", "lane": 1, "row": 4, "shape": "decision", "label": "法务部长审核"},
    {"id": "n7", "lane": 0, "row": 4, "shape": "process", "label": "采购员生成合同发起电子签章"},
    {"id": "n8", "lane": 0, "row": 5, "shape": "process", "label": "授权签字人及印章管理员签章"},
    {"id": "n9", "lane": 0, "row": 6, "shape": "process", "label": "采购员上传或等待回传最终版电子合同"},
    {"id": "n10", "lane": 0, "row": 7, "shape": "terminal", "label": "流程结束"}
  ],
  "edges": [
    {"from": "n1", "to": "n2"},
    {"from": "n2", "to": "n3"},
    {"from": "n3", "to": "n4"},
    {"from": "n4", "to": "n5"},
    {"from": "n5", "to": "n6"},
    {"from": "n6", "to": "n7"},
    {"from": "n7", "to": "n8"},
    {"from": "n8", "to": "n9"},
    {"from": "n9", "to": "n10"}
  ]
}`
	svg, err := RenderDiagramSVG(spec)
	if err != nil {
		t.Fatalf("RenderDiagramSVG failed: %v", err)
	}
	for _, want := range []string{
		"<svg ",
		`marker-end="url(#arrow)"`,
		"采购合同",
		"集团分子公司",
		"集团法务",
		"<polygon ",
		"流程结束",
	} {
		if !strings.Contains(svg, want) {
			t.Errorf("rendered SVG missing %q", want)
		}
	}
	// All 9 edges in this aligned swimlane flowchart should be crisp straight <line> connectors.
	if got := strings.Count(svg, `marker-end="url(#arrow)"`); got != 9 {
		t.Errorf("expected 9 arrow connectors, got %d", got)
	}
}

func TestWriteArtifactsWithDiagramFence(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "flow.jpg")
	if err := os.WriteFile(source, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	md := "# Flow\n\n```diagram\n" + `{
  "title": "Approval",
  "orientation": "horizontal",
  "lanes": ["Requester", "Approver"],
  "nodes": [
    {"id": "a", "lane": "Requester", "col": 0, "shape": "terminal", "label": "Submit"},
    {"id": "b", "lane": "Approver", "col": 1, "shape": "decision", "label": "Check"},
    {"id": "c", "lane": "Requester", "col": 2, "shape": "terminal", "label": "Done"}
  ],
  "edges": [
    {"from": "a", "to": "b", "label": "Send"},
    {"from": "b", "to": "c", "label": "OK"}
  ]
}` + "\n```\n"

	files, err := WriteArtifacts(filepath.Join(root, "record"), source, md)
	if err != nil {
		t.Fatalf("WriteArtifacts failed: %v", err)
	}
	gotMD, err := os.ReadFile(files.Markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotMD), "![Chart 1](charts/chart-1.svg)") || strings.Contains(string(gotMD), "```diagram") {
		t.Fatalf("diagram fence was not converted to chart image: %s", gotMD)
	}
	svgBytes, err := os.ReadFile(filepath.Join(root, "record", "charts", "chart-1.svg"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Approval", "Requester", "Approver", "Submit", "Check", "Done", "Send", "OK"} {
		if !strings.Contains(string(svgBytes), want) {
			t.Errorf("chart-1.svg missing %q", want)
		}
	}
}

func TestRenderDiagramSVGInvalidJSON(t *testing.T) {
	if _, err := RenderDiagramSVG(`{"nodes":[]}`); err == nil {
		t.Fatal("expected error for empty nodes")
	}
	if _, err := RenderDiagramSVG(`not json`); err == nil {
		t.Fatal("expected error for invalid json")
	}
}
