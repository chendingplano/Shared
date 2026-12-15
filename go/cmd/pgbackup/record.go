package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/chendingplano/shared/go/api/pgbackup"
)

// recordRun stores the outcome of an operation in the run log that health
// checks read. A failure to record is logged, never fatal: the operation
// itself already happened.
func recordRun(cfg *pgbackup.BackupConfig, logger *slog.Logger, op string, rec pgbackup.RunRecord) {
	if rec.FinishedAt.IsZero() {
		rec.FinishedAt = time.Now()
	}
	if err := pgbackup.RecordRun(cfg.BackupBaseDir, op, rec); err != nil {
		logger.Error("Could not record backup run (MID-20261215-20)", "operation", op, "error", err, "loc", "MID-20261215-20")
	}
}

// failedRun builds the record of a failed operation.
func failedRun(started time.Time, err error, remote bool) pgbackup.RunRecord {
	rec := pgbackup.RunRecord{StartedAt: started, FinishedAt: time.Now(), Error: err.Error()}
	if remote {
		rec.ErrorKind = pgbackup.ClassifyRemoteError(rec.Error)
	}
	return rec
}

// syncAndRecord copies everything missing to the remote host, records the
// outcome, clears the archive script's failure marker on success and measures
// the remote free space. It returns an error when the copy failed.
func syncAndRecord(ctx context.Context, cfg *pgbackup.BackupConfig, svc *pgbackup.BackupService, logger *slog.Logger) (*pgbackup.SyncResult, error) {
	started := time.Now()
	result, err := svc.SyncAll(ctx, logger)
	if err == nil && !result.Success {
		err = fmt.Errorf("%s", result.ErrorMsg)
	}
	if err != nil {
		rec := failedRun(started, err, true)
		recordRun(cfg, logger, pgbackup.OpRemoteSync, rec)
		logger.Error("Copying backups to the remote server failed (MID-20261215-45)",
			"error", rec.Error, "error_kind", rec.ErrorKind, "loc", "MID-20261215-45")
		return result, fmt.Errorf("copy to remote backup server failed: %w (MID-20261215-47)", err)
	}

	recordRun(cfg, logger, pgbackup.OpRemoteSync, pgbackup.RunRecord{StartedAt: started, OK: true})
	if err := pgbackup.ClearWALRemoteFailure(cfg.BackupBaseDir, time.Now()); err != nil {
		logger.Warn("Could not clear the WAL copy failure marker (MID-20261215-52)", "error", err, "loc", "MID-20261215-52")
	}
	if disk, err := svc.RemoteDiskSpace(ctx, time.Now()); err != nil {
		logger.Warn("Could not measure free space on the remote server (MID-20261215-55)", "error", err, "loc", "MID-20261215-55")
	} else if err := pgbackup.RecordRemoteDisk(cfg.BackupBaseDir, *disk); err != nil {
		logger.Warn("Could not record remote free space (MID-20261215-57)", "error", err, "loc", "MID-20261215-57")
	}
	return result, nil
}
