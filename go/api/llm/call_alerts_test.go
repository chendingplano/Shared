package llm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chendingplano/shared/go/api/loggerutil"
)

func TestExtractJSON_DefersResponseTimeoutAlertsForFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	for _, tc := range []struct {
		name       string
		recovered  bool
		wantAlerts int
	}{
		{"accepted fallback", true, 0},
		{"unrecovered", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var alerts int
			loggerutil.SetAlertSink(func(record loggerutil.AlertRecord) {
				if strings.Contains(record.Message, "ChenWeb#117") {
					alerts++
					wantLoc := record.Loc
					if !strings.HasPrefix(record.Loc, "MID-20261214-") || record.Attrs["call_loc"] != wantLoc {
						t.Errorf("provider alert location = %q, call_loc = %q, want %q for both",
							record.Loc, record.Attrs["call_loc"], wantLoc)
					}
				}
			})
			t.Cleanup(func() { loggerutil.SetAlertSink(nil) })

			client := &OpenAIJSONClient{
				BaseURL: server.URL, ModelName: "unit-test-timeout",
				HTTPClient: &http.Client{Timeout: 100 * time.Millisecond},
			}
			ctx, finish := DeferCallAlerts(context.Background())
			_, err := client.ExtractJSON(ctx, JSONExtractionInput{
				InputText: "test", PromptText: "Return JSON", PromptName: "test",
				CallReason: "test", CallLoc: "test", UserID: "test-user",
			})
			if !errors.Is(err, ErrStructuredOutputProvider) || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("error = %v, want provider timeout", err)
			}
			if strings.Contains(err.Error(), "not valid json") {
				t.Fatalf("timeout was labeled as invalid JSON: %v", err)
			}
			if alerts != 0 {
				t.Fatalf("received %d alerts before fallback outcome", alerts)
			}
			finish(tc.recovered)
			if alerts != tc.wantAlerts {
				t.Fatalf("received %d alerts, want %d", alerts, tc.wantAlerts)
			}
		})
	}
}

func TestNestedCallAlertsWaitForOuterOutcome(t *testing.T) {
	for _, recovered := range []bool{false, true} {
		alerts := 0
		outer, finishOuter := DeferCallAlerts(context.Background())
		inner, finishInner := DeferCallAlerts(outer)
		ReportCallAlert(inner, func() { alerts++ })
		finishInner(false)
		if alerts != 0 {
			t.Fatal("inner failure escaped before outer outcome")
		}
		finishOuter(recovered)
		want := 1
		if recovered {
			want = 0
		}
		if alerts != want {
			t.Fatalf("alerts = %d, want %d", alerts, want)
		}
	}
}
