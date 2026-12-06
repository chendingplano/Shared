package typstpreview

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"
)

func TestParseDiagnosticsKeepsErrorsOnly(t *testing.T) {
	out := "/tmp/x/input.typ:3:5: error: unknown variable: foo\n" +
		"/tmp/x/input.typ:7:1: warning: unused\n" +
		"not a diagnostic line\n"
	got := parseDiagnostics(out)
	if len(got) != 1 {
		t.Fatalf("want 1 error, got %d: %+v", len(got), got)
	}
	if got[0].Line != 3 || got[0].Column != 5 || got[0].Message != "unknown variable: foo" {
		t.Fatalf("unexpected diagnostic: %+v", got[0])
	}
}

func TestCompileReturnsPDF(t *testing.T) {
	if _, err := exec.LookPath("typst"); err != nil {
		t.Skip("typst not on PATH")
	}
	pdf, err := Compile(context.Background(), []byte("= Hello\n"), 30*time.Second)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if !bytes.HasPrefix(pdf, []byte("%PDF")) {
		t.Fatalf("output is not a PDF")
	}
}

func TestCompileReportsErrorLocation(t *testing.T) {
	if _, err := exec.LookPath("typst"); err != nil {
		t.Skip("typst not on PATH")
	}
	_, err := Compile(context.Background(), []byte("= Title\n#undefined_name\n"), 30*time.Second)
	var ce *CompileError
	if !errors.As(err, &ce) {
		t.Fatalf("want CompileError, got %v", err)
	}
	if len(ce.Diagnostics) == 0 || ce.Diagnostics[0].Line != 2 {
		t.Fatalf("want an error on line 2, got %+v", ce.Diagnostics)
	}
}
