package loggerutil

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A logger created before LOG_FILE_DIR and JIMO_LOG_FORMAT are set (as
// package-level loggers are, before main loads .env) must still write to the
// log file, in the requested format, once they are set. Runs in a child
// process because file logging is process-wide state.
func TestLoggerCreatedBeforeLogFileDirWritesFileLater(t *testing.T) {
	if os.Getenv("LAZY_FILE_HELPER") == "1" {
		early := CreateDefaultLogger("SHD_LFH_TEST")
		early.Info("before LOG_FILE_DIR")
		// What loading .env does:
		os.Setenv("LOG_FILE_DIR", os.Getenv("LAZY_FILE_TARGET"))
		os.Setenv("JIMO_LOG_FORMAT", os.Getenv("LAZY_FILE_FORMAT"))
		early.Info("after LOG_FILE_DIR marker-7f3a")
		late := CreateDefaultLogger("SHD_LFH_TEST3")
		late.Info("late logger marker-7f3a")
		return
	}

	for _, format := range []string{"", "json"} {
		t.Run("format="+format, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.Command(os.Args[0], "-test.run=^TestLoggerCreatedBeforeLogFileDirWritesFileLater$")
			env := []string{}
			for _, kv := range os.Environ() {
				switch strings.SplitN(kv, "=", 2)[0] {
				case "LOG_FILE_DIR", "FILE_LOGGER", "JIMO_LOG_FORMAT", "SHARED_LIB_CONFIG_DIR":
					continue
				}
				env = append(env, kv)
			}
			cmd.Env = append(env,
				"LAZY_FILE_HELPER=1",
				"LAZY_FILE_TARGET="+dir,
				"LAZY_FILE_FORMAT="+format,
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("helper failed: %v\n%s", err, out)
			}
			data, err := os.ReadFile(filepath.Join(dir, "app.log"))
			if err != nil {
				t.Fatalf("log file not written: %v", err)
			}
			if !strings.Contains(string(data), "marker-7f3a") {
				t.Fatalf("log file lacks the message logged after LOG_FILE_DIR was set:\n%s", data)
			}
			if strings.Contains(string(data), "before LOG_FILE_DIR") {
				t.Fatalf("message logged before LOG_FILE_DIR should not be in the file:\n%s", data)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) < 2 {
				t.Fatalf("want lines from the early and the late logger, got:\n%s", data)
			}
			for _, line := range lines {
				isJSON := strings.HasPrefix(line, "{")
				if isJSON != (format == "json") {
					t.Fatalf("format=%q: line in the wrong format:\n%s", format, line)
				}
			}
		})
	}
}

// A logger with no LOG_FILE_DIR at all keeps working (console only).
// Without LOG_FILE_DIR the file handler stays disabled and logging is
// console-only, as before.
func TestLazyFileHandlerWithoutFileIsDisabled(t *testing.T) {
	if os.Getenv("LOG_FILE_DIR") != "" {
		t.Skip("LOG_FILE_DIR set in the test environment")
	}
	h := newLazyFileHandler("SHD_LFH_TEST2", 0, nil)
	if h.Enabled(t.Context(), 0) {
		t.Fatalf("handler enabled without a log file")
	}
}
