package pgbackup

import (
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)

func okRun(ago time.Duration) *RunRecord {
	return &RunRecord{StartedAt: testNow.Add(-ago - time.Minute), FinishedAt: testNow.Add(-ago), OK: true}
}

func healthyInput() HealthInput {
	return HealthInput{
		Configured: true, RemoteEnabled: true, RemoteTarget: "backup.example.com:22",
		Runs: RunLog{Operations: map[string]*OperationRecord{
			OpBackup:     {Last: okRun(10 * time.Hour), LastSuccess: okRun(10 * time.Hour)},
			OpRemoteSync: {Last: okRun(10 * time.Hour), LastSuccess: okRun(10 * time.Hour)},
		}},
		WALRemote:        WALRemoteState{LastOK: &WALRemoteEvent{At: testNow.Add(-3 * time.Minute), WALFile: "0001"}},
		Archiver:         &ArchiverStats{ArchiveMode: "on", LastArchivedTime: testNow.Add(-3 * time.Minute)},
		LocalDisk:        &DiskSpace{FreeBytes: 100 << 30},
		LatestBackupSize: 3 << 30,
	}
}

func codes(h Health) string {
	var c []string
	for _, p := range h.Problems {
		c = append(c, p.Code+"="+p.Level)
	}
	return strings.Join(c, ",")
}

func TestHealthOK(t *testing.T) {
	h := EvaluateHealth(healthyInput(), testNow)
	if h.Level != HealthOK || len(h.Problems) != 0 {
		t.Fatalf("want ok, got %s: %s", h.Level, codes(h))
	}
}

func TestHealthNotConfigured(t *testing.T) {
	h := EvaluateHealth(HealthInput{}, testNow)
	if h.Level != HealthNotConfigured {
		t.Fatalf("want not_configured, got %s", h.Level)
	}
}

func TestHealthNoBackupAndOverdue(t *testing.T) {
	in := healthyInput()
	delete(in.Runs.Operations, OpBackup)
	if h := EvaluateHealth(in, testNow); h.Level != HealthFailed || !strings.Contains(codes(h), "no_backup=failed") {
		t.Fatalf("missing backup should fail: %s", codes(h))
	}

	in = healthyInput()
	in.Runs.Operations[OpBackup] = &OperationRecord{Last: okRun(30 * time.Hour), LastSuccess: okRun(30 * time.Hour)}
	if h := EvaluateHealth(in, testNow); !strings.Contains(codes(h), "backup_overdue=failed") {
		t.Fatalf("30-hour-old backup should be overdue: %s", codes(h))
	}
}

func TestHealthLastBackupFailed(t *testing.T) {
	in := healthyInput()
	in.Runs.Operations[OpBackup].Last = &RunRecord{FinishedAt: testNow.Add(-time.Hour), Error: "pg_basebackup failed"}
	h := EvaluateHealth(in, testNow)
	if h.Level != HealthFailed || !strings.Contains(codes(h), "backup_failed=failed") {
		t.Fatalf("failed attempt after a success should fail: %s", codes(h))
	}
}

// The remote address changes: every WAL copy is refused. A short run of
// failures is a warning; after WALRemoteFailingAfter it is a failure whose
// message tells the operator to check the address.
func TestHealthRemoteAddressChanged(t *testing.T) {
	refused := "ssh: connect to host 203.0.113.7 port 22: Connection refused"
	in := healthyInput()
	in.WALRemote.FirstFail = &WALRemoteEvent{At: testNow.Add(-5 * time.Minute), WALFile: "0002", Message: refused}
	in.WALRemote.LastFail = in.WALRemote.FirstFail
	if h := EvaluateHealth(in, testNow); h.Level != HealthWarning {
		t.Fatalf("5 minutes of failures should be a warning, got %s: %s", h.Level, codes(h))
	}

	in.WALRemote.FirstFail.At = testNow.Add(-45 * time.Minute)
	h := EvaluateHealth(in, testNow)
	if h.Level != HealthFailed {
		t.Fatalf("45 minutes of failures should fail, got %s", h.Level)
	}
	if msg := h.Problems[0].Message; !strings.Contains(msg, "cannot be reached") || !strings.Contains(msg, "public address") {
		t.Fatalf("message should point at the address: %s", msg)
	}

	in = healthyInput()
	in.Runs.Operations[OpRemoteSync].Last = &RunRecord{FinishedAt: testNow.Add(-time.Hour), Error: refused, ErrorKind: ClassifyRemoteError(refused)}
	if h := EvaluateHealth(in, testNow); !strings.Contains(codes(h), "remote_sync_failed=failed") {
		t.Fatalf("failed nightly copy should fail: %s", codes(h))
	}
}

func TestHealthArchiving(t *testing.T) {
	in := healthyInput()
	in.Archiver = &ArchiverStats{ArchiveMode: "off"}
	if h := EvaluateHealth(in, testNow); !strings.Contains(codes(h), "archiving_off=failed") {
		t.Fatalf("archive_mode off should fail: %s", codes(h))
	}
	in.Archiver = &ArchiverStats{ArchiveMode: "on", LastArchivedTime: testNow.Add(-time.Hour), LastFailedTime: testNow.Add(-time.Minute), LastFailedWAL: "0003"}
	if h := EvaluateHealth(in, testNow); !strings.Contains(codes(h), "archiving_failing=failed") {
		t.Fatalf("archiver failing should fail: %s", codes(h))
	}
}

func TestHealthLowDiskIsWarning(t *testing.T) {
	in := healthyInput()
	in.LocalDisk = &DiskSpace{FreeBytes: 4 << 30}
	in.Runs.RemoteDisk = &DiskSpace{FreeBytes: 1 << 30}
	h := EvaluateHealth(in, testNow)
	if h.Level != HealthWarning || !strings.Contains(codes(h), "local_disk_low") || !strings.Contains(codes(h), "remote_disk_low") {
		t.Fatalf("low disk should warn: %s %s", h.Level, codes(h))
	}
}

func TestClassifyRemoteError(t *testing.T) {
	cases := map[string]string{
		"ssh: connect to host x port 8896: Connection refused":          "unreachable",
		"ssh: connect to host x port 22: Operation timed out":           "unreachable",
		"Host key verification failed.":                                 "host_key_changed",
		"backupuser@x: Permission denied (publickey).":                  "permission_denied",
		"rsync: write failed on \"/b/x\": No space left on device (28)": "remote_disk_full",
		"something else": "other",
		"":               "",
	}
	for msg, want := range cases {
		if got := ClassifyRemoteError(msg); got != want {
			t.Errorf("%q: want %s, got %s", msg, want, got)
		}
	}
}

func TestRunLogRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := RecordRun(dir, OpBackup, RunRecord{FinishedAt: testNow, OK: true, BackupID: "20261215_020000"}); err != nil {
		t.Fatal(err)
	}
	if err := RecordRun(dir, OpBackup, RunRecord{FinishedAt: testNow.Add(time.Hour), Error: "boom"}); err != nil {
		t.Fatal(err)
	}
	log, err := ReadRunLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	op := log.Operations[OpBackup]
	if op.Last.OK || op.LastSuccess.BackupID != "20261215_020000" {
		t.Fatalf("last attempt and last success not kept apart: %+v %+v", op.Last, op.LastSuccess)
	}
}

func TestParseHelpers(t *testing.T) {
	ev := parseWALRemoteEvent("1765800000 000000010000007D000000DE ssh: connect to host x: Connection refused\n")
	if ev == nil || ev.WALFile != "000000010000007D000000DE" || !strings.Contains(ev.Message, "refused") {
		t.Fatalf("bad event: %+v", ev)
	}
	if parseWALRemoteEvent("garbage") != nil {
		t.Fatal("garbage should not parse")
	}
	d, err := parseDFOutput("Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sda2 960000000 665000000 246000000 74% /\n", testNow)
	if err != nil || d.FreeBytes != 246000000*1024 || d.TotalBytes != 960000000*1024 {
		t.Fatalf("bad df parse: %+v %v", d, err)
	}
}

// Runs the generated archive script against a remote host that refuses
// connections and checks that it records the failure, then that a later
// catch-up clears it.
func TestArchiveScriptRecordsRemoteFailure(t *testing.T) {
	for _, tool := range []string{"bash", "rsync", "ssh", "gzip"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not available")
		}
	}
	dir := t.TempDir()
	cfg := &BackupConfig{
		BackupBaseDir:     dir,
		WALArchiveDir:     filepath.Join(dir, "wal_archive"),
		LogDir:            filepath.Join(dir, "logs"),
		ArchiveScriptPath: filepath.Join(dir, "archive_wal.sh"),
		RemoteHost:        "127.0.0.1",
		RemoteUser:        "nobody",
		RemoteDir:         "/srv/pg-backup",
		RemotePort:        1, // nothing listens here: connection refused
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := NewBackupService(cfg).installArchiveScript(logger); err != nil {
		t.Fatal(err)
	}
	wal := filepath.Join(dir, "000000010000000000000001")
	if err := os.WriteFile(wal, []byte("wal bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", cfg.ArchiveScriptPath, wal, filepath.Base(wal))
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("archive script must succeed locally even when the remote fails: %v: %s", err, out)
	}
	st := ReadWALRemoteState(dir)
	if st.FirstFail == nil || st.LastFail == nil || st.LastOK != nil {
		t.Fatalf("failure not recorded: %+v", st)
	}
	if ClassifyRemoteError(st.LastFail.Message) != "unreachable" {
		t.Fatalf("reason should read as unreachable: %q", st.LastFail.Message)
	}

	if err := ClearWALRemoteFailure(dir, testNow); err != nil {
		t.Fatal(err)
	}
	if st := ReadWALRemoteState(dir); st.FirstFail != nil || st.LastOK == nil {
		t.Fatalf("catch-up did not clear the failure: %+v", st)
	}
}

func TestHealthRemoteProbe(t *testing.T) {
	dir := t.TempDir()
	refused := "remote command failed: exit status 255: ssh: connect to host 203.0.113.7 port 22: Connection refused"
	first := testNow.Add(-30 * time.Minute)
	for _, at := range []time.Time{first, testNow.Add(-10 * time.Minute)} {
		if err := RecordRun(dir, OpRemoteProbe, RunRecord{FinishedAt: at, Error: refused, ErrorKind: ClassifyRemoteError(refused)}); err != nil {
			t.Fatal(err)
		}
	}
	log, _ := ReadRunLog(dir)
	if !log.Operations[OpRemoteProbe].FailingSince.Equal(first) {
		t.Fatalf("failing-since should be the first failure: %v", log.Operations[OpRemoteProbe].FailingSince)
	}
	in := healthyInput()
	in.Runs.Operations[OpRemoteProbe] = log.Operations[OpRemoteProbe]
	h := EvaluateHealth(in, testNow)
	if h.Level != HealthFailed || !strings.Contains(codes(h), "remote_unreachable=failed") {
		t.Fatalf("30 minutes unreachable should fail: %s", codes(h))
	}

	if err := RecordRun(dir, OpRemoteProbe, RunRecord{FinishedAt: testNow, OK: true}); err != nil {
		t.Fatal(err)
	}
	log, _ = ReadRunLog(dir)
	in.Runs.Operations[OpRemoteProbe] = log.Operations[OpRemoteProbe]
	if h := EvaluateHealth(in, testNow); h.Level != HealthOK {
		t.Fatalf("a successful probe should clear it: %s", codes(h))
	}
}
