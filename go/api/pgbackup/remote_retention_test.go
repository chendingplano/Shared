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

func TestParseRemoteBackupListIgnoresOtherNames(t *testing.T) {
	out := "20261215_060639\n20261214_020000\nnotes.txt\n20261213_02000\n../etc\n\n"
	got := parseRemoteBackupList(out)
	if len(got) != 2 {
		t.Fatalf("want 2 backups, got %d: %+v", len(got), got)
	}
	if got[0].ID != "20261215_060639" || got[0].StartTime.Hour() != 6 {
		t.Fatalf("unexpected first backup: %+v", got[0])
	}
}

func TestPlanRemoteRetention(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.Local)
	day := func(d int) remoteBackup {
		ts := now.AddDate(0, 0, -d)
		return remoteBackup{ID: ts.Format("20060102_150405"), StartTime: ts}
	}
	backups := []remoteBackup{day(40), day(1), day(20), day(3), day(10), day(30)}

	// Keep 2 newest, plus anything younger than 14 days.
	keep, drop, oldest := planRemoteRetention(backups, 2, 14, now)
	if len(keep) != 3 || len(drop) != 3 {
		t.Fatalf("want 3 kept and 3 dropped, got %d and %d", len(keep), len(drop))
	}
	if !oldest.Equal(day(10).StartTime) {
		t.Fatalf("oldest kept should be 10 days old, got %v", oldest)
	}
	for _, b := range drop {
		if !b.StartTime.Before(now.AddDate(0, 0, -14)) {
			t.Fatalf("dropped a backup younger than 14 days: %s", b.ID)
		}
	}

	// The count wins over the age: old backups inside the count are kept.
	keep, drop, _ = planRemoteRetention(backups, 5, 1, now)
	if len(keep) != 5 || len(drop) != 1 || drop[0].ID != day(40).ID {
		t.Fatalf("want 5 kept and only the 40-day-old one dropped, got keep=%d drop=%+v", len(keep), drop)
	}

	// Nothing kept means no WAL cutoff.
	_, _, oldest = planRemoteRetention(nil, 3, 7, now)
	if !oldest.IsZero() {
		t.Fatalf("want zero cutoff with no backups, got %v", oldest)
	}
}

func TestCheckRemotePath(t *testing.T) {
	for _, ok := range []string{"/home/backupuser/pg-backup", "/home/backupuser/pg-backup/", "/data/pg-backup_1/base"} {
		if err := checkRemotePath(ok); err != nil {
			t.Errorf("%q should be accepted: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/", "/home", "relative/path", "/home/x/../y", "/home/a b", "/home/a;rm -rf ~", "/home/$HOME", "/home/`id`", "~/backups"} {
		if err := checkRemotePath(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestArchiveScriptCarriesRemoteSettings(t *testing.T) {
	dir := t.TempDir()
	cfg := &BackupConfig{
		BackupBaseDir:     dir,
		WALArchiveDir:     filepath.Join(dir, "wal_archive"),
		LogDir:            filepath.Join(dir, "logs"),
		ArchiveScriptPath: filepath.Join(dir, "archive_wal.sh"),
		RemoteHost:        "backup.example.com",
		RemoteUser:        "backupuser",
		RemoteDir:         "/srv/pg-backup",
		RemotePort:        2222,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := NewBackupService(cfg).installArchiveScript(logger); err != nil {
		t.Fatalf("install: %v", err)
	}
	body, err := os.ReadFile(cfg.ArchiveScriptPath)
	if err != nil {
		t.Fatal(err)
	}
	script := string(body)
	for _, want := range []string{
		`REMOTE_HOST="${PG_BACKUP_REMOTE_HOST:-backup.example.com}"`,
		`REMOTE_USER="${PG_BACKUP_REMOTE_USER:-backupuser}"`,
		`REMOTE_DIR="${PG_BACKUP_REMOTE_DIR:-/srv/pg-backup}"`,
		`REMOTE_PORT="${PG_BACKUP_REMOTE_PORT:-2222}"`,
		"BatchMode=yes",
		"ConnectTimeout=15",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %s", want)
		}
	}
	if _, err := os.Stat(cfg.ArchiveScriptPath + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("temporary script file left behind")
	}
	if out, err := exec.Command("bash", "-n", cfg.ArchiveScriptPath).CombinedOutput(); err != nil {
		t.Fatalf("script is not valid bash: %v: %s", err, out)
	}

	// Without a remote host the script must not try to copy.
	cfg.RemoteHost = ""
	if err := NewBackupService(cfg).installArchiveScript(logger); err != nil {
		t.Fatalf("install without remote: %v", err)
	}
	body, _ = os.ReadFile(cfg.ArchiveScriptPath)
	if !strings.Contains(string(body), `REMOTE_HOST="${PG_BACKUP_REMOTE_HOST:-}"`) {
		t.Errorf("script without remote should have an empty default host")
	}
}

func TestArchiveScriptRejectsUnsafeHost(t *testing.T) {
	dir := t.TempDir()
	cfg := &BackupConfig{
		BackupBaseDir:     dir,
		ArchiveScriptPath: filepath.Join(dir, "archive_wal.sh"),
		RemoteHost:        "host\"; rm -rf ~; \"",
		RemoteUser:        "u",
		RemoteDir:         "/srv/pg-backup",
		RemotePort:        22,
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := NewBackupService(cfg).installArchiveScript(logger); err == nil {
		t.Fatal("want an error for a host with shell characters")
	}
}
