// Package typstpreview compiles Typst source to PDF for previews. The source is compiled alone in
// a temporary folder, so a document never reads files outside what was sent. Callers decide
// which source they may compile; this package only runs the typst command and reads its output.
package typstpreview

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ErrUnavailable means the typst command cannot be found on this machine.
var ErrUnavailable = errors.New("typst command not found")

// ErrTimeout means the compile did not finish within the time limit.
var ErrTimeout = errors.New("typst compile timed out")

// Diagnostic is one compile error. Line and Column are 1-based, as Typst reports them.
type Diagnostic struct {
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Message string `json:"message"`
}

// CompileError is returned when the source does not compile. Diagnostics may be empty when
// Typst's output could not be read; Raw holds the command output for logs.
type CompileError struct {
	Diagnostics []Diagnostic
	Raw         string
}

func (e *CompileError) Error() string { return "typst compile failed" }

var diagLine = regexp.MustCompile(`^(.+?):(\d+):(\d+): (error|warning): (.*)$`)

// Compile returns the PDF bytes for source. The compile is killed after timeout, along with any
// child process it started.
func Compile(ctx context.Context, source []byte, timeout time.Duration) ([]byte, error) {
	bin, err := exec.LookPath("typst")
	if err != nil {
		return nil, ErrUnavailable
	}
	work, err := os.MkdirTemp("", "typst-preview-")
	if err != nil {
		return nil, fmt.Errorf("make work folder: %w", err)
	}
	defer os.RemoveAll(work)

	input := filepath.Join(work, "input.typ")
	if err := os.WriteFile(input, source, 0o644); err != nil {
		return nil, fmt.Errorf("write source: %w", err)
	}
	out := filepath.Join(work, "out.pdf")

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "compile", "--root", work, "--diagnostic-format", "short", input, out)
	cmd.Dir = work
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	output, runErr := cmd.CombinedOutput()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, ErrTimeout
	}
	if runErr != nil {
		text := strings.ReplaceAll(string(bytes.TrimSpace(output)), work+string(filepath.Separator), "")
		return nil, &CompileError{Diagnostics: parseDiagnostics(text), Raw: text}
	}
	pdf, err := os.ReadFile(out)
	if err != nil {
		return nil, fmt.Errorf("read pdf: %w", err)
	}
	return pdf, nil
}

// parseDiagnostics reads Typst's short diagnostics and keeps the errors only.
func parseDiagnostics(text string) []Diagnostic {
	diags := []Diagnostic{}
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		m := diagLine.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m == nil || m[4] != "error" {
			continue
		}
		line, _ := strconv.Atoi(m[2])
		col, _ := strconv.Atoi(m[3])
		diags = append(diags, Diagnostic{Line: line, Column: col, Message: m[5]})
	}
	return diags
}
