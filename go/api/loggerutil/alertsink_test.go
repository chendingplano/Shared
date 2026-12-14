package loggerutil

import "testing"

func TestAlertSinkReceivesWarnAndError(t *testing.T) {
	var got []AlertRecord
	SetAlertSink(func(r AlertRecord) { got = append(got, r) })
	defer SetAlertSink(nil)

	l := CreateDefaultLogger("TEST_LOC")
	l.Info("ignored")
	l.Warn("w", "k", 1)
	l.Error("e")

	if len(got) != 2 || got[0].Level != "WARN" || got[1].Level != "ERROR" {
		t.Fatalf("unexpected records: %+v", got)
	}
	if got[0].Attrs["k"] != "1" || got[0].Loc != "TEST_LOC" || got[0].Message != "w" {
		t.Fatalf("bad record: %+v", got[0])
	}
}

func TestLLMUsageIDsInAlertMessages(t *testing.T) {
	const message = "Model request failed (MID-20261214-01)"
	for _, tc := range []struct {
		name string
		args []any
		want string
	}{
		{"failed request", []any{"event_id", "llm-first"}, " public.llm_usage_event IDs: llm-first."},
		{"retry chain", []any{"failure_history", `[{"event_id":"llm-first"},{"event_id":"llm-second"}]`, "event_id", "llm-second", "accepted_event_id", "llm-third"}, " public.llm_usage_event IDs: llm-first, llm-second, llm-third."},
		{"explicit ids", []any{"llm_usage_event_ids", []string{"llm-first", "llm-first", "llm-second"}}, " public.llm_usage_event IDs: llm-first, llm-second."},
		{"workflow event", []any{"event_id", "evt-workflow"}, ""},
		{"no saved row", []any{"llm_usage_event_id", ""}, " public.llm_usage_event ID: unavailable (no usage row was saved)."},
		{"malformed history", []any{"failure_history", "not json"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var records []AlertRecord
			SetAlertSink(func(r AlertRecord) { records = append(records, r) })
			t.Cleanup(func() { SetAlertSink(nil) })
			logger := CreateDefaultLogger("test-usage-alert")
			logger.Warn(message, tc.args...)
			logger.Error(message, tc.args...)
			want := "Model request failed" + tc.want + " (MID-20261214-01)"
			if len(records) != 2 {
				t.Fatalf("got %d alerts, want 2", len(records))
			}
			for _, r := range records {
				if r.Message != want {
					t.Errorf("message = %q, want %q", r.Message, want)
				}
			}
			if twice := withLLMUsageEventIDs(want, tc.args); twice != want {
				t.Errorf("formatting twice duplicated IDs: %q", twice)
			}
		})
	}
}
