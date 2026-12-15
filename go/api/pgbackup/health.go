package pgbackup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// This file records the outcome of every backup operation and turns those
// records into a health verdict that dashboards and alarms can show.
//
// Records live in <PG_BACKUP_DIR>/state:
//   - runs.json: the last attempt and the last success of each operation
//     (base backup, remote sync, cleanup, remote cleanup), written by pgbackup.
//   - wal_remote_last_ok, wal_remote_last_fail, wal_remote_first_fail: written
//     by the WAL archive script after each attempt to copy a WAL file to the
//     remote host. Each holds one line: "<unix seconds> <wal file> <message>".
//     wal_remote_first_fail marks when the current run of failures began and is
//     removed by the next success.

// Operation names used in run records.
const (
	OpBackup        = "backup"
	OpRemoteSync    = "remote_sync"
	OpCleanup       = "cleanup"
	OpRemoteCleanup = "remote_cleanup"
	// OpRemoteProbe is a regular check that the remote host still answers,
	// independent of database activity (see ProbeRemote).
	OpRemoteProbe = "remote_probe"
)

// Health levels, from best to worst. NotConfigured means backups are not set up
// at all on this machine.
const (
	HealthOK            = "ok"
	HealthWarning       = "warning"
	HealthFailed        = "failed"
	HealthNotConfigured = "not_configured"
)

// Thresholds for the health verdict. Backups run daily, so a day plus a margin
// for a slow run is allowed before the last success counts as overdue.
const (
	BackupOverdueAfter     = 26 * time.Hour
	RemoteSyncOverdueAfter = 26 * time.Hour
	// A WAL copy that keeps failing for this long is a failure, not a blip.
	WALRemoteFailingAfter = 20 * time.Minute
	// Warn when the free space left is less than this many latest backups.
	FreeSpaceBackupMultiple = 2
)

// RunRecord is the outcome of one operation.
type RunRecord struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	OK         bool      `json:"ok"`
	Error      string    `json:"error,omitempty"`
	// ErrorKind classifies a remote failure (see ClassifyRemoteError).
	ErrorKind string `json:"error_kind,omitempty"`
	BackupID  string `json:"backup_id,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
}

// OperationRecord holds the last attempt and the last success of an operation.
type OperationRecord struct {
	Last        *RunRecord `json:"last,omitempty"`
	LastSuccess *RunRecord `json:"last_success,omitempty"`
	// FailingSince is when the current run of failures began; zero after a
	// success.
	FailingSince time.Time `json:"failing_since,omitempty"`
}

// DiskSpace is the space on the file system that holds a backup folder.
type DiskSpace struct {
	FreeBytes  int64     `json:"free_bytes"`
	TotalBytes int64     `json:"total_bytes"`
	MeasuredAt time.Time `json:"measured_at"`
}

// RunLog is the content of state/runs.json.
type RunLog struct {
	Operations map[string]*OperationRecord `json:"operations"`
	// RemoteDisk is measured on the remote host after each sync or cleanup.
	RemoteDisk *DiskSpace `json:"remote_disk,omitempty"`
}

// WALRemoteEvent is one line written by the archive script.
type WALRemoteEvent struct {
	At      time.Time `json:"at"`
	WALFile string    `json:"wal_file"`
	Message string    `json:"message,omitempty"`
}

// WALRemoteState is what the archive script recorded about copying WAL files
// to the remote host. A nil field means the event has not happened.
type WALRemoteState struct {
	LastOK    *WALRemoteEvent `json:"last_ok,omitempty"`
	LastFail  *WALRemoteEvent `json:"last_fail,omitempty"`
	FirstFail *WALRemoteEvent `json:"first_fail,omitempty"`
}

// ArchiverStats is PostgreSQL's own view of WAL archiving (pg_stat_archiver).
type ArchiverStats struct {
	ArchiveMode      string    `json:"archive_mode"`
	ArchivedCount    int64     `json:"archived_count"`
	LastArchivedWAL  string    `json:"last_archived_wal,omitempty"`
	LastArchivedTime time.Time `json:"last_archived_time,omitempty"`
	FailedCount      int64     `json:"failed_count"`
	LastFailedWAL    string    `json:"last_failed_wal,omitempty"`
	LastFailedTime   time.Time `json:"last_failed_time,omitempty"`
}

// HealthInput is everything EvaluateHealth looks at.
type HealthInput struct {
	Configured    bool
	RemoteEnabled bool
	RemoteTarget  string // host:port, for messages
	Runs          RunLog
	WALRemote     WALRemoteState
	// Archiver is nil when PostgreSQL could not be asked.
	Archiver         *ArchiverStats
	LocalDisk        *DiskSpace
	LatestBackupSize int64
}

// Problem is one reason the backup is not fully healthy. Code is stable, so
// alarms can be keyed on it; Message is written for an operator.
type Problem struct {
	Code    string    `json:"code"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
	Since   time.Time `json:"since,omitempty"`
}

// Health is the verdict: the worst level of its problems, or ok.
type Health struct {
	Level     string    `json:"level"`
	Problems  []Problem `json:"problems"`
	CheckedAt time.Time `json:"checked_at"`
}

func (r *RunLog) op(name string) *OperationRecord {
	if r.Operations == nil {
		r.Operations = map[string]*OperationRecord{}
	}
	rec := r.Operations[name]
	if rec == nil {
		rec = &OperationRecord{}
		r.Operations[name] = rec
	}
	return rec
}

// StateDir returns the folder that holds run records and WAL copy state.
func StateDir(backupBaseDir string) string {
	return filepath.Join(backupBaseDir, "state")
}

func runLogPath(backupBaseDir string) string {
	return filepath.Join(StateDir(backupBaseDir), "runs.json")
}

// ReadRunLog reads state/runs.json. A missing file gives an empty log.
func ReadRunLog(backupBaseDir string) (RunLog, error) {
	var log RunLog
	data, err := os.ReadFile(runLogPath(backupBaseDir))
	if errors.Is(err, os.ErrNotExist) {
		return log, nil
	}
	if err != nil {
		return log, fmt.Errorf("read backup run log: %w (MID-20261215-80)", err)
	}
	if err := json.Unmarshal(data, &log); err != nil {
		return log, fmt.Errorf("parse backup run log %s: %w (MID-20261215-83)", runLogPath(backupBaseDir), err)
	}
	return log, nil
}

// writeRunLog replaces state/runs.json atomically.
func writeRunLog(backupBaseDir string, log RunLog) error {
	if err := os.MkdirAll(StateDir(backupBaseDir), 0700); err != nil {
		return fmt.Errorf("create backup state folder: %w (MID-20261215-91)", err)
	}
	data, err := json.MarshalIndent(log, "", "  ")
	if err != nil {
		return err
	}
	tmp := runLogPath(backupBaseDir) + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return fmt.Errorf("write backup run log: %w (MID-20261215-99)", err)
	}
	return os.Rename(tmp, runLogPath(backupBaseDir))
}

// updateRunLog applies change to state/runs.json under an exclusive file
// lock: the backup jobs and a health checker in another process may record at
// the same time.
func updateRunLog(backupBaseDir string, change func(*RunLog)) error {
	if err := os.MkdirAll(StateDir(backupBaseDir), 0700); err != nil {
		return fmt.Errorf("create backup state folder: %w (MID-20261215-09)", err)
	}
	lock, err := os.OpenFile(filepath.Join(StateDir(backupBaseDir), "runs.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return fmt.Errorf("open backup run log lock: %w (MID-20261215-13)", err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return fmt.Errorf("lock backup run log: %w (MID-20261215-17)", err)
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)

	log, err := ReadRunLog(backupBaseDir)
	if err != nil {
		// A damaged file must not stop new records: start again.
		log = RunLog{}
	}
	change(&log)
	return writeRunLog(backupBaseDir, log)
}

// RecordRun stores the outcome of one operation in state/runs.json.
func RecordRun(backupBaseDir, operation string, rec RunRecord) error {
	return updateRunLog(backupBaseDir, func(log *RunLog) {
		op := log.op(operation)
		op.Last = &rec
		if rec.OK {
			op.LastSuccess = &rec
			op.FailingSince = time.Time{}
		} else if op.FailingSince.IsZero() {
			op.FailingSince = rec.FinishedAt
		}
	})
}

// RecordRemoteDisk stores the remote host's free space in state/runs.json.
func RecordRemoteDisk(backupBaseDir string, disk DiskSpace) error {
	return updateRunLog(backupBaseDir, func(log *RunLog) { log.RemoteDisk = &disk })
}

// ProbeRemote checks that the remote host still answers by measuring its free
// space over SSH, and records the outcome. The archive script only reaches the
// remote host when the database writes, so without this a remote host that
// became unreachable (for example after its address changed) would go
// unnoticed on a quiet database until the nightly backup.
func ProbeRemote(ctx context.Context, cfg *BackupConfig, now time.Time) error {
	if !cfg.RemoteEnabled() {
		return nil
	}
	disk, err := NewBackupService(cfg).RemoteDiskSpace(ctx, now)
	if err != nil {
		rec := RunRecord{StartedAt: now, FinishedAt: time.Now(), Error: err.Error()}
		rec.ErrorKind = ClassifyRemoteError(rec.Error)
		if recErr := RecordRun(cfg.BackupBaseDir, OpRemoteProbe, rec); recErr != nil {
			return recErr
		}
		return err
	}
	if err := RecordRun(cfg.BackupBaseDir, OpRemoteProbe, RunRecord{StartedAt: now, FinishedAt: time.Now(), OK: true}); err != nil {
		return err
	}
	return RecordRemoteDisk(cfg.BackupBaseDir, *disk)
}

// ReadWALRemoteState reads the files the archive script writes.
func ReadWALRemoteState(backupBaseDir string) WALRemoteState {
	dir := StateDir(backupBaseDir)
	return WALRemoteState{
		LastOK:    readWALRemoteEvent(filepath.Join(dir, "wal_remote_last_ok")),
		LastFail:  readWALRemoteEvent(filepath.Join(dir, "wal_remote_last_fail")),
		FirstFail: readWALRemoteEvent(filepath.Join(dir, "wal_remote_first_fail")),
	}
}

func readWALRemoteEvent(path string) *WALRemoteEvent {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return parseWALRemoteEvent(string(data))
}

// parseWALRemoteEvent parses "<unix seconds> <wal file> <message>".
func parseWALRemoteEvent(line string) *WALRemoteEvent {
	fields := strings.SplitN(strings.TrimSpace(line), " ", 3)
	if len(fields) < 2 {
		return nil
	}
	secs, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return nil
	}
	ev := &WALRemoteEvent{At: time.Unix(secs, 0), WALFile: fields[1]}
	if len(fields) == 3 {
		ev.Message = strings.TrimSpace(fields[2])
	}
	return ev
}

// ClearWALRemoteFailure records that every WAL file has reached the remote
// host, after a full sync caught up the ones the archive script missed.
func ClearWALRemoteFailure(backupBaseDir string, now time.Time) error {
	dir := StateDir(backupBaseDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	line := fmt.Sprintf("%d catch-up-sync\n", now.Unix())
	if err := os.WriteFile(filepath.Join(dir, "wal_remote_last_ok"), []byte(line), 0600); err != nil {
		return fmt.Errorf("record WAL catch-up: %w (MID-20261215-17)", err)
	}
	if err := os.Remove(filepath.Join(dir, "wal_remote_first_fail")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// LocalDiskSpace measures the file system that holds path.
func LocalDiskSpace(path string, now time.Time) (*DiskSpace, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return nil, fmt.Errorf("measure free space of %s: %w (MID-20261215-29)", path, err)
	}
	bsize := int64(st.Bsize)
	return &DiskSpace{
		FreeBytes:  int64(st.Bavail) * bsize,
		TotalBytes: int64(st.Blocks) * bsize,
		MeasuredAt: now,
	}, nil
}

// ReadArchiverStats asks PostgreSQL how WAL archiving is going.
func ReadArchiverStats(ctx context.Context, db *sql.DB) (*ArchiverStats, error) {
	st := &ArchiverStats{}
	var lastArchivedWAL, lastFailedWAL sql.NullString
	var lastArchived, lastFailed sql.NullTime
	err := db.QueryRowContext(ctx, `
		SELECT current_setting('archive_mode'),
		       archived_count, last_archived_wal, last_archived_time,
		       failed_count, last_failed_wal, last_failed_time
		FROM pg_stat_archiver`).Scan(&st.ArchiveMode,
		&st.ArchivedCount, &lastArchivedWAL, &lastArchived,
		&st.FailedCount, &lastFailedWAL, &lastFailed)
	if err != nil {
		return nil, fmt.Errorf("read WAL archiving statistics: %w (MID-20261215-52)", err)
	}
	st.LastArchivedWAL, st.LastFailedWAL = lastArchivedWAL.String, lastFailedWAL.String
	if lastArchived.Valid {
		st.LastArchivedTime = lastArchived.Time
	}
	if lastFailed.Valid {
		st.LastFailedTime = lastFailed.Time
	}
	return st, nil
}

// ClassifyRemoteError names the likely cause of a failed SSH or rsync call, so
// an operator knows where to look.
func ClassifyRemoteError(msg string) string {
	m := strings.ToLower(msg)
	switch {
	case m == "":
		return ""
	case strings.Contains(m, "host key verification failed"),
		strings.Contains(m, "remote host identification has changed"):
		return "host_key_changed"
	case strings.Contains(m, "connection refused"),
		strings.Contains(m, "timed out"),
		strings.Contains(m, "no route to host"),
		strings.Contains(m, "network is unreachable"),
		strings.Contains(m, "could not resolve hostname"),
		strings.Contains(m, "connection closed by"),
		strings.Contains(m, "connection reset"),
		strings.Contains(m, "exit status 255"):
		return "unreachable"
	case strings.Contains(m, "permission denied"):
		return "permission_denied"
	case strings.Contains(m, "no space left"), strings.Contains(m, "disk quota"):
		return "remote_disk_full"
	default:
		return "other"
	}
}

// remoteHint turns an error kind into advice for the operator.
func remoteHint(kind, target string) string {
	switch kind {
	case "unreachable":
		return fmt.Sprintf("The remote backup server %s cannot be reached. Check that it is running, and whether its public address or port forwarding has changed; then update PG_BACKUP_REMOTE_HOST / PG_BACKUP_REMOTE_PORT and run 'pgbackup init'.", target)
	case "host_key_changed":
		return fmt.Sprintf("The remote backup server %s presented a different SSH host key. The address may now point at another machine. Verify the server before trusting the new key.", target)
	case "permission_denied":
		return fmt.Sprintf("The remote backup server %s refused the SSH key or the backup folder is not writable.", target)
	case "remote_disk_full":
		return fmt.Sprintf("The remote backup server %s is out of disk space.", target)
	default:
		return ""
	}
}

// EvaluateHealth turns the records into a verdict. It is pure, so it can be
// tested and shared by the command line, dashboards and alarms.
func EvaluateHealth(in HealthInput, now time.Time) Health {
	h := Health{Level: HealthOK, Problems: []Problem{}, CheckedAt: now}
	if !in.Configured {
		h.Level = HealthNotConfigured
		h.Problems = append(h.Problems, Problem{Code: "not_configured", Level: HealthWarning,
			Message: "Database backup is not set up on this server (PG_BACKUP_DIR is not set)."})
		return h
	}
	add := func(p Problem) { h.Problems = append(h.Problems, p) }

	// Full backups.
	backup := in.Runs.Operations[OpBackup]
	switch {
	case backup == nil || backup.LastSuccess == nil:
		p := Problem{Code: "no_backup", Level: HealthFailed,
			Message: "No successful full backup has been recorded. The database cannot be restored from this backup."}
		if backup != nil && backup.Last != nil && !backup.Last.OK {
			p.Message += " Last attempt failed: " + backup.Last.Error
			p.Since = backup.Last.FinishedAt
		}
		add(p)
	default:
		if backup.Last != nil && !backup.Last.OK && backup.Last.FinishedAt.After(backup.LastSuccess.FinishedAt) {
			add(Problem{Code: "backup_failed", Level: HealthFailed, Since: backup.Last.FinishedAt,
				Message: "The last full backup failed: " + backup.Last.Error})
		}
		if age := now.Sub(backup.LastSuccess.FinishedAt); age > BackupOverdueAfter {
			add(Problem{Code: "backup_overdue", Level: HealthFailed, Since: backup.LastSuccess.FinishedAt.Add(BackupOverdueAfter),
				Message: fmt.Sprintf("The last successful full backup is %s old; one is expected every day. Check that the nightly backup job is loaded and running.", roundAge(age))})
		}
	}

	// WAL archiving on this machine, as PostgreSQL sees it.
	if a := in.Archiver; a != nil {
		if a.ArchiveMode != "on" && a.ArchiveMode != "always" {
			add(Problem{Code: "archiving_off", Level: HealthFailed,
				Message: "PostgreSQL is not archiving its changes (archive_mode is " + a.ArchiveMode + "). Changes made after the last full backup cannot be restored."})
		} else if !a.LastFailedTime.IsZero() && a.LastFailedTime.After(a.LastArchivedTime) {
			add(Problem{Code: "archiving_failing", Level: HealthFailed, Since: a.LastFailedTime,
				Message: fmt.Sprintf("PostgreSQL cannot archive its change files (last failure on %s). Unarchived files pile up in the database folder until this is fixed.", a.LastFailedWAL)})
		}
	}

	// Copies to the remote host.
	if in.RemoteEnabled {
		sync := in.Runs.Operations[OpRemoteSync]
		switch {
		case sync == nil || sync.LastSuccess == nil:
			p := Problem{Code: "remote_never_synced", Level: HealthFailed,
				Message: "No backup has been copied to the remote backup server " + in.RemoteTarget + " yet."}
			if sync != nil && sync.Last != nil && !sync.Last.OK {
				p.Since = sync.Last.FinishedAt
				p.Message += " " + firstNonEmpty(remoteHint(sync.Last.ErrorKind, in.RemoteTarget), "Last attempt failed: "+sync.Last.Error)
			}
			add(p)
		default:
			if sync.Last != nil && !sync.Last.OK && sync.Last.FinishedAt.After(sync.LastSuccess.FinishedAt) {
				add(Problem{Code: "remote_sync_failed", Level: HealthFailed, Since: sync.Last.FinishedAt,
					Message: "Copying the backup to the remote backup server failed. " +
						firstNonEmpty(remoteHint(sync.Last.ErrorKind, in.RemoteTarget), sync.Last.Error)})
			}
			if age := now.Sub(sync.LastSuccess.FinishedAt); age > RemoteSyncOverdueAfter {
				add(Problem{Code: "remote_sync_overdue", Level: HealthFailed, Since: sync.LastSuccess.FinishedAt.Add(RemoteSyncOverdueAfter),
					Message: fmt.Sprintf("The remote copy was last brought up to date %s ago.", roundAge(age))})
			}
		}

		if ff := in.WALRemote.FirstFail; ff != nil {
			last := in.WALRemote.LastFail
			if last == nil {
				last = ff
			}
			hint := firstNonEmpty(remoteHint(ClassifyRemoteError(last.Message), in.RemoteTarget), last.Message)
			p := Problem{Code: "wal_remote_failing", Since: ff.At,
				Message: fmt.Sprintf("Change files have not reached the remote backup server since %s. %s", ff.At.Format("2006-01-02 15:04"), hint)}
			if now.Sub(ff.At) >= WALRemoteFailingAfter {
				p.Level = HealthFailed
			} else {
				p.Level = HealthWarning
			}
			add(p)
		}

		if pr := in.Runs.Operations[OpRemoteProbe]; pr != nil && pr.Last != nil && !pr.Last.OK && !pr.FailingSince.IsZero() {
			p := Problem{Code: "remote_unreachable", Since: pr.FailingSince,
				Message: firstNonEmpty(remoteHint(pr.Last.ErrorKind, in.RemoteTarget),
					"The remote backup server "+in.RemoteTarget+" does not answer: "+pr.Last.Error)}
			if now.Sub(pr.FailingSince) >= WALRemoteFailingAfter {
				p.Level = HealthFailed
			} else {
				p.Level = HealthWarning
			}
			add(p)
		}

		if rc := in.Runs.Operations[OpRemoteCleanup]; rc != nil && rc.Last != nil && !rc.Last.OK {
			add(Problem{Code: "remote_cleanup_failed", Level: HealthWarning, Since: rc.Last.FinishedAt,
				Message: "Removing old backups from the remote backup server failed: " + rc.Last.Error})
		}
		if d := in.Runs.RemoteDisk; d != nil && in.LatestBackupSize > 0 && d.FreeBytes < FreeSpaceBackupMultiple*in.LatestBackupSize {
			add(Problem{Code: "remote_disk_low", Level: HealthWarning, Since: d.MeasuredAt,
				Message: fmt.Sprintf("The remote backup server has %s free, less than two full backups.", FormatBytes(d.FreeBytes))})
		}
	}

	if c := in.Runs.Operations[OpCleanup]; c != nil && c.Last != nil && !c.Last.OK {
		add(Problem{Code: "cleanup_failed", Level: HealthWarning, Since: c.Last.FinishedAt,
			Message: "Removing old local backups failed: " + c.Last.Error})
	}
	if d := in.LocalDisk; d != nil && in.LatestBackupSize > 0 && d.FreeBytes < FreeSpaceBackupMultiple*in.LatestBackupSize {
		add(Problem{Code: "local_disk_low", Level: HealthWarning, Since: d.MeasuredAt,
			Message: fmt.Sprintf("The disk that holds the backups has %s free, less than two full backups.", FormatBytes(d.FreeBytes))})
	}

	for _, p := range h.Problems {
		if p.Level == HealthFailed {
			h.Level = HealthFailed
			break
		}
		if p.Level == HealthWarning {
			h.Level = HealthWarning
		}
	}
	return h
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func roundAge(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	}
	return fmt.Sprintf("%d hours", int(d.Hours()))
}

// FormatBytes renders a size for people, e.g. "2.8 GB".
func FormatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

// BackupStats are the figures a dashboard shows next to the verdict.
type BackupStats struct {
	BackupDir         string                      `json:"backup_dir"`
	BackupCount       int                         `json:"backup_count"`
	BackupsBytes      int64                       `json:"backups_bytes"`
	LatestBackupID    string                      `json:"latest_backup_id,omitempty"`
	LatestBackupTime  time.Time                   `json:"latest_backup_time,omitempty"`
	LatestBackupBytes int64                       `json:"latest_backup_bytes,omitempty"`
	OldestBackupTime  time.Time                   `json:"oldest_backup_time,omitempty"`
	WALFileCount      int                         `json:"wal_file_count"`
	WALBytes          int64                       `json:"wal_bytes"`
	NewestWALTime     time.Time                   `json:"newest_wal_time,omitempty"`
	LocalDisk         *DiskSpace                  `json:"local_disk,omitempty"`
	RemoteEnabled     bool                        `json:"remote_enabled"`
	RemoteTarget      string                      `json:"remote_target,omitempty"`
	RemoteDisk        *DiskSpace                  `json:"remote_disk,omitempty"`
	RetainCount       int                         `json:"retain_count"`
	RetainDays        int                         `json:"retain_days"`
	RemoteRetainCount int                         `json:"remote_retain_count,omitempty"`
	RemoteRetainDays  int                         `json:"remote_retain_days,omitempty"`
	Operations        map[string]*OperationRecord `json:"operations"`
	WALRemote         WALRemoteState              `json:"wal_remote"`
	Archiver          *ArchiverStats              `json:"archiver,omitempty"`
}

// HealthReport is the verdict together with the figures behind it.
type HealthReport struct {
	Health Health       `json:"health"`
	Stats  *BackupStats `json:"stats,omitempty"`
}

// CheckHealth reads the backup configuration from the environment (the same
// PG_BACKUP_* settings pgbackup uses), the run records, the backup folders and,
// when db is not nil, PostgreSQL's archiving statistics, and returns the
// verdict. It never changes anything. When PG_BACKUP_DIR is not set the
// verdict is not_configured.
func CheckHealth(ctx context.Context, db *sql.DB, now time.Time) HealthReport {
	if os.Getenv("PG_BACKUP_DIR") == "" {
		return HealthReport{Health: EvaluateHealth(HealthInput{}, now)}
	}
	cfg, err := LoadConfig()
	if err != nil {
		return HealthReport{Health: Health{Level: HealthFailed, CheckedAt: now, Problems: []Problem{{
			Code: "config_invalid", Level: HealthFailed,
			Message: "The backup settings are incomplete, so backups cannot run: " + err.Error()}}}}
	}
	return CheckHealthWithConfig(ctx, cfg, db, now)
}

// CheckHealthWithConfig is CheckHealth for a configuration already loaded.
func CheckHealthWithConfig(ctx context.Context, cfg *BackupConfig, db *sql.DB, now time.Time) HealthReport {
	svc := NewBackupServiceWithDB(cfg, db)
	stats := &BackupStats{
		BackupDir:     cfg.BackupBaseDir,
		RemoteEnabled: cfg.RemoteEnabled(),
		RetainCount:   cfg.RetainCount,
		RetainDays:    cfg.RetainDays,
	}
	if cfg.RemoteEnabled() {
		stats.RemoteTarget = fmt.Sprintf("%s:%d", cfg.RemoteHost, cfg.RemotePort)
		stats.RemoteRetainCount, stats.RemoteRetainDays = cfg.RemoteRetainCount, cfg.RemoteRetainDays
	}

	in := HealthInput{Configured: true, RemoteEnabled: cfg.RemoteEnabled(), RemoteTarget: stats.RemoteTarget}
	var problems []Problem
	runs, err := ReadRunLog(cfg.BackupBaseDir)
	if err != nil {
		problems = append(problems, Problem{Code: "run_log_unreadable", Level: HealthWarning, Message: err.Error()})
	}
	in.Runs = runs
	in.WALRemote = ReadWALRemoteState(cfg.BackupBaseDir)
	stats.Operations, stats.WALRemote, stats.RemoteDisk = runs.Operations, in.WALRemote, runs.RemoteDisk

	if backups, err := svc.ListBackups(); err == nil {
		stats.BackupCount = len(backups)
		for _, b := range backups {
			stats.BackupsBytes += b.SizeBytes
			if stats.LatestBackupTime.IsZero() || b.StartTime.After(stats.LatestBackupTime) {
				stats.LatestBackupID, stats.LatestBackupTime, stats.LatestBackupBytes = b.BackupID, b.StartTime, b.SizeBytes
			}
			if stats.OldestBackupTime.IsZero() || b.StartTime.Before(stats.OldestBackupTime) {
				stats.OldestBackupTime = b.StartTime
			}
		}
	}
	in.LatestBackupSize = stats.LatestBackupBytes
	// Backups made before run records existed (or by another tool) count as
	// successes, so an existing backup is never reported as missing.
	if stats.LatestBackupID != "" {
		if op := in.Runs.op(OpBackup); op.LastSuccess == nil || op.LastSuccess.FinishedAt.Before(stats.LatestBackupTime) {
			op.LastSuccess = &RunRecord{StartedAt: stats.LatestBackupTime, FinishedAt: stats.LatestBackupTime,
				OK: true, BackupID: stats.LatestBackupID, SizeBytes: stats.LatestBackupBytes}
			if op.Last == nil {
				op.Last = op.LastSuccess
			}
		}
	}
	if n, size, err := svc.CountWALFiles(); err == nil {
		stats.WALFileCount, stats.WALBytes = n, size
	}
	if _, t, err := svc.GetNewestWALFile(); err == nil {
		stats.NewestWALTime = t
	}
	if d, err := LocalDiskSpace(cfg.BackupBaseDir, now); err == nil {
		stats.LocalDisk, in.LocalDisk = d, d
	}
	if db != nil {
		if a, err := ReadArchiverStats(ctx, db); err == nil {
			stats.Archiver, in.Archiver = a, a
		} else {
			problems = append(problems, Problem{Code: "archiver_unreadable", Level: HealthWarning, Message: err.Error()})
		}
	}

	h := EvaluateHealth(in, now)
	h.Problems = append(h.Problems, problems...)
	if len(problems) > 0 && h.Level == HealthOK {
		h.Level = HealthWarning
	}
	return HealthReport{Health: h, Stats: stats}
}
