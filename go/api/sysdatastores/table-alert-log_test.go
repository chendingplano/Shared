package sysdatastores

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/chendingplano/shared/go/api/loggerutil"
)

func TestInsertAlertLogStoresTheRecordBeforeReturning(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	mock.ExpectExec(`INSERT INTO public.jimo_alert_log`).
		WithArgs("ERROR", "disk is full", "req-1", "20261116-671", "flow", []byte(`{"service":"doc-processor"}`), at).
		WillReturnResult(sqlmock.NewResult(1, 1))
	err = InsertAlertLog(context.Background(), db, loggerutil.AlertRecord{
		Level: "ERROR", Message: "disk is full", ReqID: "req-1", Loc: "20261116-671", CallFlow: "flow",
		Attrs: map[string]string{"service": "doc-processor"}, Time: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestInsertAlertLogReturnsTheDatabaseError(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectExec(`INSERT INTO public.jimo_alert_log`).WillReturnError(errors.New("connection refused"))
	if err := InsertAlertLog(context.Background(), db, loggerutil.AlertRecord{Level: "WARN", Message: "x"}); err == nil {
		t.Fatal("a failed insert was reported as stored")
	}
}
