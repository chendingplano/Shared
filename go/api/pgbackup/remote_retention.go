package pgbackup

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"time"
)

// backupIDPattern matches the IDs PerformBaseBackup gives base backups
// (20060102_150405, local time). Only directories with such names are ever
// deleted on the remote host.
var backupIDPattern = regexp.MustCompile(`^[0-9]{8}_[0-9]{6}$`)

// RemoteRetentionResult reports what remote cleanup did.
type RemoteRetentionResult struct {
	DeletedBackups  []string `json:"deleted_backups"`
	RetainedBackups []string `json:"retained_backups"`
	DeletedWALFiles int      `json:"deleted_wal_files"`
}

// remoteBackup is one base backup directory on the remote host.
type remoteBackup struct {
	ID        string
	StartTime time.Time
}

// planRemoteRetention decides which remote backups to keep and which to delete,
// with the same rules as local retention: always keep the newest retainCount,
// and delete the rest once they are older than retainDays. It also returns the
// start time of the oldest backup kept, which is the cutoff for WAL files
// (zero when nothing is kept).
func planRemoteRetention(backups []remoteBackup, retainCount, retainDays int, now time.Time) (keep, drop []remoteBackup, oldestKept time.Time) {
	sorted := append([]remoteBackup(nil), backups...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].StartTime.After(sorted[j].StartTime) })

	cutoff := now.AddDate(0, 0, -retainDays)
	for i, b := range sorted {
		if i < retainCount || !b.StartTime.Before(cutoff) {
			keep = append(keep, b)
			continue
		}
		drop = append(drop, b)
	}
	if len(keep) > 0 {
		oldestKept = keep[len(keep)-1].StartTime
	}
	return keep, drop, oldestKept
}

// parseRemoteBackupList turns the output of `ls -1` on the remote base
// directory into backups, ignoring every name that is not a backup ID.
func parseRemoteBackupList(output string) []remoteBackup {
	var backups []remoteBackup
	for _, line := range strings.Split(output, "\n") {
		name := strings.TrimSpace(line)
		if !backupIDPattern.MatchString(name) {
			continue
		}
		start, err := time.ParseInLocation("20060102_150405", name, time.Local)
		if err != nil {
			continue
		}
		backups = append(backups, remoteBackup{ID: name, StartTime: start})
	}
	return backups
}

// ApplyRemoteRetention removes old base backups and WAL files from the remote
// host. Remote sync never deletes anything, so without this the remote copy
// grows without limit.
//
// A WAL file is deleted only when it was archived before the oldest base
// backup that is kept: such a file is older than anything a restore from the
// kept backups can need. rsync -a keeps the local archive time as the remote
// file's modification time, which is what the comparison uses. Timeline
// history files are always kept. When no backup is kept, no WAL file is
// deleted.
func (s *BackupService) ApplyRemoteRetention(ctx context.Context, logger *slog.Logger) (*RemoteRetentionResult, error) {
	if !s.config.RemoteEnabled() {
		return nil, fmt.Errorf("remote sync not configured: set PG_BACKUP_REMOTE_HOST (MID-20261215-84)")
	}

	remoteRoot := strings.TrimSuffix(s.config.RemoteBaseDir(), "/")
	if err := checkRemotePath(remoteRoot); err != nil {
		return nil, err
	}
	remoteBase := remoteRoot + "/base"
	remoteWAL := remoteRoot + "/wal_archive"

	logger.Info("Applying remote retention policy (MID-20261215-94)",
		"remote", s.remoteTarget()+":"+remoteRoot,
		"retain_days", s.config.RemoteRetainDays,
		"retain_count", s.config.RemoteRetainCount,
		"loc", "MID-20261215-94")

	output, err := s.runRemote(ctx, fmt.Sprintf("mkdir -p %s && ls -1 %s", remoteBase, remoteBase))
	if err != nil {
		return nil, fmt.Errorf("failed to list remote backups: %w (MID-20261215-02)", err)
	}

	keep, drop, oldestKept := planRemoteRetention(parseRemoteBackupList(output),
		s.config.RemoteRetainCount, s.config.RemoteRetainDays, time.Now())

	result := &RemoteRetentionResult{DeletedBackups: []string{}, RetainedBackups: []string{}}
	for _, b := range keep {
		result.RetainedBackups = append(result.RetainedBackups, b.ID)
	}

	for _, b := range drop {
		// b.ID matched backupIDPattern, so the path holds no shell characters.
		if _, err := s.runRemote(ctx, fmt.Sprintf("rm -rf %s/%s", remoteBase, b.ID)); err != nil {
			logger.Warn("Failed to delete remote backup (MID-20261215-16)",
				"backup_id", b.ID, "error", err, "loc", "MID-20261215-16")
			continue
		}
		result.DeletedBackups = append(result.DeletedBackups, b.ID)
		logger.Info("Deleted remote backup (MID-20261215-21)",
			"backup_id", b.ID, "loc", "MID-20261215-21")
	}

	if oldestKept.IsZero() {
		logger.Info("No remote backup kept; leaving remote WAL files alone (MID-20261215-26)",
			"loc", "MID-20261215-26")
		return result, nil
	}

	// GNU find: -newermt @<epoch> compares with the modification time. The
	// command avoids '!' because csh would treat it as history expansion.
	findCmd := fmt.Sprintf(
		"mkdir -p %s && find %s -maxdepth 1 -type f -name '*.gz' -not -name '*.history*' -not -newermt @%d -print -delete",
		remoteWAL, remoteWAL, oldestKept.Unix())
	output, err = s.runRemote(ctx, findCmd)
	if err != nil {
		return result, fmt.Errorf("failed to delete old remote WAL files: %w (MID-20261215-38)", err)
	}
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) != "" {
			result.DeletedWALFiles++
		}
	}

	logger.Info("Remote retention policy applied (MID-20261215-46)",
		"deleted_backups", len(result.DeletedBackups),
		"retained_backups", len(result.RetainedBackups),
		"deleted_wal_files", result.DeletedWALFiles,
		"wal_cutoff", oldestKept.Format(time.RFC3339),
		"loc", "MID-20261215-46")
	return result, nil
}
