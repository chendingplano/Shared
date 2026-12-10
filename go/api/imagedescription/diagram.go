package imagedescription

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"math"
	"strings"
)

// DiagramSpec is a structured representation of a flowchart or swimlane diagram.
// Converting a structured spec to SVG deterministically guarantees exact lane
// boundaries, aligned nodes, enclosing frames, and boundary-to-boundary connectors.
type DiagramSpec struct {
	Title       string        `json:"title,omitempty"`
	Orientation string        `json:"orientation,omitempty"` // "vertical" (default) or "horizontal"
	Lanes       []string      `json:"lanes,omitempty"`
	Nodes       []DiagramNode `json:"nodes"`
	Edges       []DiagramEdge `json:"edges,omitempty"`
}

// DiagramLaneRef accepts either a 0-based integer lane index or a lane name string.
type DiagramLaneRef struct {
	Index int
	Name  string
	Set   bool
}

func (l *DiagramLaneRef) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var idx int
	if err := json.Unmarshal(data, &idx); err == nil {
		l.Index = idx
		l.Set = true
		return nil
	}
	var name string
	if err := json.Unmarshal(data, &name); err == nil {
		l.Name = strings.TrimSpace(name)
		l.Set = true
		return nil
	}
	return fmt.Errorf("invalid lane reference %s (MID-20261210-47)", trimmed)
}

type DiagramNode struct {
	ID    string         `json:"id"`
	Lane  DiagramLaneRef `json:"lane"`
	Row   int            `json:"row"`
	Col   *int           `json:"col,omitempty"`
	Shape string         `json:"shape,omitempty"` // terminal, process, decision, oval, circle
	Label string         `json:"label"`
}

type DiagramEdge struct {
	From     string `json:"from"`
	To       string `json:"to"`
	FromSide string `json:"from_side,omitempty"` // top, bottom, left, right
	ToSide   string `json:"to_side,omitempty"`   // top, bottom, left, right
	Label    string `json:"label,omitempty"`
}

type laidOutNode struct {
	spec       DiagramNode
	col, row   int     // visual grid column (left->right) and row (top->bottom)
	cx, cy     float64 // center in SVG coordinates
	w, h       float64 // bounding width and height
	shape      string  // normalized: terminal, process, decision, ellipse
	labelLines []string
}

func (n laidOutNode) port(side string) (float64, float64) {
	switch side {
	case "top":
		return n.cx, n.cy - n.h/2
	case "bottom":
		return n.cx, n.cy + n.h/2
	case "left":
		return n.cx - n.w/2, n.cy
	case "right":
		return n.cx + n.w/2, n.cy
	default:
		return n.cx, n.cy + n.h/2
	}
}

// RenderDiagramSVG parses a structured JSON diagram specification and renders
// a static SVG with exact swimlane geometry and orthogonal node-to-node connectors.
func RenderDiagramSVG(rawJSON string) (string, error) {
	var spec DiagramSpec
	if err := json.Unmarshal([]byte(strings.TrimSpace(rawJSON)), &spec); err != nil {
		return "", fmt.Errorf("parse diagram JSON failed: %w (MID-20261210-96)", err)
	}
	if len(spec.Nodes) == 0 {
		return "", fmt.Errorf("diagram has no nodes (MID-20261210-99)")
	}

	horizontal := strings.EqualFold(strings.TrimSpace(spec.Orientation), "horizontal")
	hasLanes := len(spec.Lanes) > 0

	resolveLaneIndex := func(ref DiagramLaneRef) int {
		if !ref.Set {
			return 0
		}
		if ref.Name != "" {
			for i, name := range spec.Lanes {
				if strings.EqualFold(strings.TrimSpace(name), ref.Name) {
					return i
				}
			}
			return 0
		}
		if ref.Index < 0 {
			return 0
		}
		if hasLanes && ref.Index >= len(spec.Lanes) {
			return len(spec.Lanes) - 1
		}
		return ref.Index
	}

	nodes := make([]laidOutNode, 0, len(spec.Nodes))
	byID := make(map[string]int, len(spec.Nodes))
	maxCol, maxRow := 0, 0

	for _, n := range spec.Nodes {
		id := strings.TrimSpace(n.ID)
		if id == "" {
			return "", fmt.Errorf("diagram node is missing id (MID-20261210-33)")
		}
		if _, dup := byID[id]; dup {
			return "", fmt.Errorf("duplicate diagram node id %q (MID-20261210-36)", id)
		}
		var col, row int
		if horizontal {
			// Horizontal swimlanes: lanes are stacked rows; steps go left-to-right.
			row = resolveLaneIndex(n.Lane)
			if n.Col != nil {
				col = *n.Col
			} else {
				col = n.Row
			}
		} else {
			// Vertical swimlanes (default): lanes are side-by-side columns; steps go top-to-bottom.
			if hasLanes {
				col = resolveLaneIndex(n.Lane)
			} else if n.Col != nil {
				col = *n.Col
			} else if n.Lane.Set {
				col = resolveLaneIndex(n.Lane)
			}
			row = n.Row
		}
		if col < 0 {
			col = 0
		}
		if row < 0 {
			row = 0
		}
		if col > maxCol {
			maxCol = col
		}
		if row > maxRow {
			maxRow = row
		}
		shape := normalizeDiagramShape(n.Shape)
		lines := wrapDiagramLabel(n.Label, shape)
		w, h := computeNodeSize(shape, lines)
		byID[id] = len(nodes)
		nodes = append(nodes, laidOutNode{
			spec:       n,
			col:        col,
			row:        row,
			w:          w,
			h:          h,
			shape:      shape,
			labelLines: lines,
		})
	}

	numCols := maxCol + 1
	numRows := maxRow + 1
	if hasLanes {
		if horizontal && len(spec.Lanes) > numRows {
			numRows = len(spec.Lanes)
		}
		if !horizontal && len(spec.Lanes) > numCols {
			numCols = len(spec.Lanes)
		}
	}

	// Compute column widths and row heights from actual node sizes + comfortable gutters.
	colW := make([]float64, numCols)
	rowH := make([]float64, numRows)
	const (
		minColW   = 180.0
		minRowH   = 76.0
		colPadX   = 56.0
		rowPadY   = 34.0
		margin    = 24.0
		titleH    = 36.0
		laneHeadH = 32.0
		laneHeadW = 44.0
	)
	for i := range colW {
		colW[i] = minColW
	}
	for i := range rowH {
		rowH[i] = minRowH
	}
	for _, n := range nodes {
		if need := n.w + colPadX; need > colW[n.col] {
			colW[n.col] = need
		}
		if need := n.h + rowPadY; need > rowH[n.row] {
			rowH[n.row] = need
		}
	}
	// Ensure lane headers fit comfortably in vertical lanes.
	if hasLanes && !horizontal {
		for i, name := range spec.Lanes {
			if need := estimateLabelWidth(name, 13) + 32; need > colW[i] {
				colW[i] = need
			}
		}
	}

	hasTitle := strings.TrimSpace(spec.Title) != ""
	frameX := margin
	frameY := margin
	gridX := frameX
	gridY := frameY
	if hasTitle {
		gridY += titleH
	}
	if hasLanes {
		if horizontal {
			gridX += laneHeadW
		} else {
			gridY += laneHeadH
		}
	}

	colX := make([]float64, numCols+1)
	colX[0] = gridX
	for c := 0; c < numCols; c++ {
		colX[c+1] = colX[c] + colW[c]
	}
	rowY := make([]float64, numRows+1)
	rowY[0] = gridY
	for r := 0; r < numRows; r++ {
		rowY[r+1] = rowY[r] + rowH[r]
	}

	frameW := colX[numCols] - frameX
	frameH := rowY[numRows] - frameY
	totalW := frameX + frameW + margin
	totalH := frameY + frameH + margin

	// Place every node at the exact center of its (col, row) cell.
	occupied := make(map[[2]int]bool, len(nodes))
	for i := range nodes {
		n := &nodes[i]
		n.cx = (colX[n.col] + colX[n.col+1]) / 2
		n.cy = (rowY[n.row] + rowY[n.row+1]) / 2
		occupied[[2]int{n.col, n.row}] = true
	}

	var b strings.Builder
	fmt.Fprintf(&b,
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.0f %.0f" width="%.0f" height="%.0f">`+"\n",
		totalW, totalH, totalW, totalH,
	)
	b.WriteString(`  <defs>` + "\n")
	b.WriteString(`    <marker id="arrow" markerWidth="8" markerHeight="8" refX="7" refY="4" orient="auto">` + "\n")
	b.WriteString(`      <path d="M0,0 L8,4 L0,8 Z" fill="#222222"/>` + "\n")
	b.WriteString(`    </marker>` + "\n")
	b.WriteString(`  </defs>` + "\n")
	fmt.Fprintf(&b, `  <rect x="0" y="0" width="%.0f" height="%.0f" fill="white"/>`+"\n", totalW, totalH)

	// Draw swimlane / title frame if lanes or title are present.
	if hasLanes || hasTitle {
		fmt.Fprintf(&b, `  <rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" fill="none" stroke="#222222" stroke-width="1.8"/>`+"\n",
			frameX, frameY, frameW, frameH)
		if hasTitle {
			fmt.Fprintf(&b, `  <text x="%.1f" y="%.1f" text-anchor="middle" font-size="15" font-weight="bold" fill="#222222">%s</text>`+"\n",
				frameX+frameW/2, frameY+titleH/2+5, escapeDiagramXML(strings.TrimSpace(spec.Title)))
			fmt.Fprintf(&b, `  <line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#222222" stroke-width="1.4"/>`+"\n",
				frameX, frameY+titleH, frameX+frameW, frameY+titleH)
		}
		if hasLanes && !horizontal {
			headTop := frameY
			if hasTitle {
				headTop += titleH
			}
			headBot := headTop + laneHeadH
			fmt.Fprintf(&b, `  <line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#222222" stroke-width="1.4"/>`+"\n",
				frameX, headBot, frameX+frameW, headBot)
			for c := 0; c < len(spec.Lanes); c++ {
				if c > 0 {
					fmt.Fprintf(&b, `  <line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#222222" stroke-width="1.4"/>`+"\n",
						colX[c], headTop, colX[c], frameY+frameH)
				}
				fmt.Fprintf(&b, `  <text x="%.1f" y="%.1f" text-anchor="middle" font-size="13" fill="#222222">%s</text>`+"\n",
					(colX[c]+colX[c+1])/2, headTop+laneHeadH/2+5, escapeDiagramXML(strings.TrimSpace(spec.Lanes[c])))
			}
		} else if hasLanes && horizontal {
			headRight := frameX + laneHeadW
			fmt.Fprintf(&b, `  <line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#222222" stroke-width="1.4"/>`+"\n",
				headRight, gridY, headRight, frameY+frameH)
			for r := 0; r < len(spec.Lanes); r++ {
				if r > 0 {
					fmt.Fprintf(&b, `  <line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#222222" stroke-width="1.4"/>`+"\n",
						frameX, rowY[r], frameX+frameW, rowY[r])
				}
				fmt.Fprintf(&b, `  <text x="%.1f" y="%.1f" text-anchor="middle" font-size="12" fill="#222222">%s</text>`+"\n",
					frameX+laneHeadW/2, (rowY[r]+rowY[r+1])/2+4, escapeDiagramXML(strings.TrimSpace(spec.Lanes[r])))
			}
		}
	}

	// Draw nodes.
	for _, n := range nodes {
		writeDiagramNodeSVG(&b, n)
	}

	// Draw connectors.
	for _, e := range spec.Edges {
		srcIdx, okSrc := byID[strings.TrimSpace(e.From)]
		dstIdx, okDst := byID[strings.TrimSpace(e.To)]
		if !okSrc || !okDst || srcIdx == dstIdx {
			continue
		}
		writeDiagramEdgeSVG(&b, nodes[srcIdx], nodes[dstIdx], e, colX, rowY, occupied)
	}

	b.WriteString("</svg>")
	return b.String(), nil
}

func normalizeDiagramShape(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "terminal", "start", "end", "rounded", "roundrect", "terminator":
		return "terminal"
	case "decision", "diamond", "rhombus", "condition":
		return "decision"
	case "oval", "ellipse", "circle":
		return "ellipse"
	default:
		return "process"
	}
}

func wrapDiagramLabel(label, shape string) []string {
	label = strings.TrimSpace(label)
	if label == "" {
		return nil
	}
	maxUnits := 12.0 // ~6 CJK chars or ~12 Latin chars per line
	switch shape {
case "decision":
		maxUnits = 11.0
	case "terminal":
		maxUnits = 12.0
	}

	var out []string
	for _, para := range strings.Split(strings.ReplaceAll(label, "\r\n", "\n"), "\n") {
		para = strings.TrimSpace(para)
		if para == "" {
			continue
		}
		var cur strings.Builder
		curW := 0.0
		for _, r := range para {
			rw := runeWidthUnits(r)
			if curW > 0 && curW+rw > maxUnits {
				out = append(out, strings.TrimSpace(cur.String()))
				cur.Reset()
				curW = 0
				if r == ' ' {
					continue
				}
			}
			cur.WriteRune(r)
			curW += rw
		}
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func runeWidthUnits(r rune) float64 {
	if r > 0x2E7F {
		return 2.0 // CJK full-width
	}
	return 1.0
}

func estimateLabelWidth(s string, fontSize float64) float64 {
	units := 0.0
	for _, r := range s {
		if r > 0x2E7F {
			units += 1.02
		} else {
			units += 0.56
		}
	}
	return units * fontSize
}

func computeNodeSize(shape string, lines []string) (float64, float64) {
	fontSize := 11.5
	lineH := 15.0
	maxTextW := 0.0
	for _, l := range lines {
		if w := estimateLabelWidth(l, fontSize); w > maxTextW {
			maxTextW = w
		}
	}
	textH := float64(len(lines)) * lineH
	if textH < lineH {
		textH = lineH
	}
	switch shape {
	case "terminal":
		w := math.Max(112, maxTextW+32)
		h := math.Max(40, textH+16)
		return w, h
	case "decision":
		w := math.Max(124, maxTextW*1.65+24)
		h := math.Max(64, textH*1.8+18)
		return w, h
	case "ellipse":
		w := math.Max(116, maxTextW+34)
		h := math.Max(44, textH+18)
		return w, h
	default: // process
		w := math.Max(124, maxTextW+24)
		h := math.Max(46, textH+18)
		return w, h
	}
}

func writeDiagramNodeSVG(b *strings.Builder, n laidOutNode) {
	x := n.cx - n.w/2
	y := n.cy - n.h/2
	switch n.shape {
	case "terminal":
		r := n.h / 2
		fmt.Fprintf(b, `  <rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="%.1f" ry="%.1f" fill="white" stroke="#222222" stroke-width="1.4"/>`+"\n",
			x, y, n.w, n.h, r, r)
	case "decision":
		fmt.Fprintf(b, `  <polygon points="%.1f,%.1f %.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="white" stroke="#222222" stroke-width="1.4"/>`+"\n",
			n.cx, y, x+n.w, n.cy, n.cx, y+n.h, x, n.cy)
	case "ellipse":
		fmt.Fprintf(b, `  <ellipse cx="%.1f" cy="%.1f" rx="%.1f" ry="%.1f" fill="white" stroke="#222222" stroke-width="1.4"/>`+"\n",
			n.cx, n.cy, n.w/2, n.h/2)
	default:
		fmt.Fprintf(b, `  <rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" fill="white" stroke="#222222" stroke-width="1.4"/>`+"\n",
			x, y, n.w, n.h)
	}

	if len(n.labelLines) == 0 {
		return
	}
	fontSize := 11.5
	lineH := 15.0
	totalTextH := float64(len(n.labelLines)) * lineH
	firstBaseline := n.cy - totalTextH/2 + lineH*0.78
	for i, line := range n.labelLines {
		ly := firstBaseline + float64(i)*lineH
		fmt.Fprintf(b, `  <text x="%.1f" y="%.1f" text-anchor="middle" font-size="%.1f" fill="#222222">%s</text>`+"\n",
			n.cx, ly, fontSize, escapeDiagramXML(line))
	}
}

func chooseEdgeSides(src, dst laidOutNode, e DiagramEdge) (string, string) {
	fromSide := normalizeSide(e.FromSide)
	toSide := normalizeSide(e.ToSide)
	if fromSide != "" && toSide != "" {
		return fromSide, toSide
	}

	dc := dst.col - src.col
	dr := dst.row - src.row

	if dc == 0 {
		if dr > 0 {
			if fromSide == "" {
				fromSide = "bottom"
			}
			if toSide == "" {
				toSide = "top"
			}
		} else {
			if fromSide == "" {
				fromSide = "left"
			}
			if toSide == "" {
				toSide = "left"
			}
		}
		return fromSide, toSide
	}

	if dr == 0 {
		if dc > 0 {
			if fromSide == "" {
				fromSide = "right"
			}
			if toSide == "" {
				toSide = "left"
			}
		} else {
			if fromSide == "" {
				fromSide = "left"
			}
			if toSide == "" {
				toSide = "right"
			}
		}
		return fromSide, toSide
	}

	// Different column and different row.
	if dc > 0 {
		if fromSide == "" {
			fromSide = "right"
		}
		if toSide == "" {
			if dr > 0 {
				toSide = "top"
			} else {
				toSide = "bottom"
			}
		}
	} else {
		if fromSide == "" {
			fromSide = "left"
		}
		if toSide == "" {
			if dr > 0 {
				toSide = "top"
			} else {
				toSide = "bottom"
			}
		}
	}
	return fromSide, toSide
}

func normalizeSide(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "top", "bottom", "left", "right":
		return strings.ToLower(strings.TrimSpace(s))
	default:
		return ""
	}
}

func writeDiagramEdgeSVG(
	b *strings.Builder,
	src, dst laidOutNode,
	e DiagramEdge,
	colX, rowY []float64,
	occupied map[[2]int]bool,
) {
	fromSide, toSide := chooseEdgeSides(src, dst, e)
	x1, y1 := src.port(fromSide)
	x2, y2 := dst.port(toSide)

	type pt struct{ x, y float64 }
	var pts []pt

	hasObstacleVertical := func(col, rA, rB int) bool {
		lo, hi := rA, rB
		if lo > hi {
			lo, hi = hi, lo
		}
		for r := lo + 1; r < hi; r++ {
			if occupied[[2]int{col, r}] {
				return true
			}
		}
		return false
	}
	hasObstacleHorizontal := func(row, cA, cB int) bool {
		lo, hi := cA, cB
		if lo > hi {
			lo, hi = hi, lo
		}
		for c := lo + 1; c < hi; c++ {
			if occupied[[2]int{c, row}] {
				return true
			}
		}
		return false
	}

	switch {
	case math.Abs(x1-x2) < 0.5 && (fromSide == "bottom" && toSide == "top" || fromSide == "top" && toSide == "bottom"):
		if !hasObstacleVertical(src.col, src.row, dst.row) {
			pts = []pt{{x1, y1}, {x2, y2}}
		} else {
			chX := colX[src.col] + 12
			lx1, ly1 := src.port("left")
			lx2, ly2 := dst.port("left")
			pts = []pt{{lx1, ly1}, {chX, ly1}, {chX, ly2}, {lx2, ly2}}
		}
	case math.Abs(y1-y2) < 0.5 && (fromSide == "right" && toSide == "left" || fromSide == "left" && toSide == "right"):
		if !hasObstacleHorizontal(src.row, src.col, dst.col) {
			pts = []pt{{x1, y1}, {x2, y2}}
		} else {
			chY := rowY[src.row] + 10
			tx1, ty1 := src.port("top")
			tx2, ty2 := dst.port("top")
			pts = []pt{{tx1, ty1}, {tx1, chY}, {tx2, chY}, {tx2, ty2}}
		}
	case fromSide == "left" && toSide == "left":
		chX := math.Min(x1, x2) - 18
		if colX[src.col]+8 < chX {
			chX = colX[src.col] + 10
		}
		pts = []pt{{x1, y1}, {chX, y1}, {chX, y2}, {x2, y2}}
	case fromSide == "right" && toSide == "right":
		chX := math.Max(x1, x2) + 18
		if colX[src.col+1]-8 > chX {
			chX = colX[src.col+1] - 10
		}
		pts = []pt{{x1, y1}, {chX, y1}, {chX, y2}, {x2, y2}}
	case (fromSide == "right" || fromSide == "left") && (toSide == "top" || toSide == "bottom"):
		pts = []pt{{x1, y1}, {x2, y1}, {x2, y2}}
	case (fromSide == "top" || fromSide == "bottom") && (toSide == "left" || toSide == "right"):
		pts = []pt{{x1, y1}, {x1, y2}, {x2, y2}}
	case (fromSide == "right" && toSide == "left") || (fromSide == "left" && toSide == "right"):
		midX := (x1 + x2) / 2
		pts = []pt{{x1, y1}, {midX, y1}, {midX, y2}, {x2, y2}}
	default:
		midY := (y1 + y2) / 2
		pts = []pt{{x1, y1}, {x1, midY}, {x2, midY}, {x2, y2}}
	}

	if len(pts) == 2 {
		fmt.Fprintf(b, `  <line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="#222222" stroke-width="1.4" marker-end="url(#arrow)"/>`+"\n",
			pts[0].x, pts[0].y, pts[1].x, pts[1].y)
	} else if len(pts) > 2 {
		var d strings.Builder
		fmt.Fprintf(&d, "M %.1f %.1f", pts[0].x, pts[0].y)
		for _, p := range pts[1:] {
			fmt.Fprintf(&d, " L %.1f %.1f", p.x, p.y)
		}
		fmt.Fprintf(b, `  <path d="%s" fill="none" stroke="#222222" stroke-width="1.4" marker-end="url(#arrow)"/>`+"\n", d.String())
	}

	if lbl := strings.TrimSpace(e.Label); lbl != "" && len(pts) >= 2 {
		mx := (pts[0].x + pts[1].x) / 2
		my := (pts[0].y + pts[1].y) / 2
		if math.Abs(pts[0].x-pts[1].x) < 1 {
			mx += 10
		} else {
			my -= 6
		}
		fmt.Fprintf(b, `  <text x="%.1f" y="%.1f" text-anchor="middle" font-size="10.5" fill="#222222">%s</text>`+"\n",
			mx, my, escapeDiagramXML(lbl))
	}
}

func escapeDiagramXML(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}
