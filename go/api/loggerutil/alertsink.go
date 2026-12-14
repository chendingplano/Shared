package loggerutil

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

// Usage IDs stay in attributes for filtering and also appear in the message
// operators read. Workflow event_id values are not usage event IDs.
func withLLMUsageEventIDs(message string, args []any) string {
	var ids []string
	explicit := false
	seen := make(map[string]bool)
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && id != "<nil>" && !seen[id] && !strings.Contains(message, id) {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	for i := 0; i+1 < len(args); i += 2 {
		key, value := fmt.Sprint(args[i]), args[i+1]
		switch key {
		case "event_id", "accepted_event_id":
			if id := fmt.Sprint(value); strings.HasPrefix(id, "llm-") {
				add(id)
			}
		case "llm_usage_event_id", "usage_event_id":
			explicit = true
			add(fmt.Sprint(value))
		case "llm_usage_event_ids", "usage_event_ids":
			if values, ok := value.([]string); ok {
				for _, id := range values {
					add(id)
				}
			}
		case "failure_history":
			var history []struct {
				EventID string `json:"event_id"`
			}
			if json.Unmarshal([]byte(fmt.Sprint(value)), &history) == nil {
				for _, failure := range history {
					add(failure.EventID)
				}
			}
		}
	}
	if len(ids) == 0 && (!explicit || strings.Contains(message, "public.llm_usage_event")) {
		return message
	}
	detail := " public.llm_usage_event IDs: " + strings.Join(ids, ", ") + "."
	if len(ids) == 0 {
		detail = " public.llm_usage_event ID: unavailable (no usage row was saved)."
	}
	// Keep the call site's message location at the end.
	if pos := strings.LastIndex(message, " (MID-"); pos >= 0 && strings.HasSuffix(message, ")") {
		return message[:pos] + detail + message[pos:]
	}
	return message + detail
}

// AlertRecord is a WARN or ERROR event emitted by a JimoLogger.
type AlertRecord struct {
	Level    string // "WARN" or "ERROR"
	Message  string // message as passed by the caller, without the req prefix
	ReqID    string
	Loc      string // the loc the logger was created with
	CallFlow string
	Attrs    map[string]string // key-value args, values rendered with fmt.Sprint
	Time     time.Time
}

// AlertSink receives every WARN/ERROR. It is called synchronously on the
// logging goroutine, so it must be fast and must never log through a
// JimoLogger (that would recurse).
type AlertSink func(AlertRecord)

var alertSink atomic.Pointer[AlertSink]

// SetAlertSink installs the sink (nil removes it). The shared library cannot
// import sysdatastores from here (import cycle), so sysdatastores registers
// its database writer through this hook.
func SetAlertSink(sink AlertSink) {
	if sink == nil {
		alertSink.Store(nil)
		return
	}
	alertSink.Store(&sink)
}

func (l *JimoLoggerImpl) emitAlert(level, message, callFlow string, args []any) {
	sink := alertSink.Load()
	if sink == nil {
		return
	}
	attrs := make(map[string]string, len(args)/2)
	for i := 0; i < len(args); i += 2 {
		key := fmt.Sprint(args[i])
		if i+1 < len(args) {
			attrs[key] = fmt.Sprint(args[i+1])
		} else {
			attrs[key] = ""
		}
	}
	(*sink)(AlertRecord{
		Level:    level,
		Message:  message,
		ReqID:    l.reqID,
		Loc:      l.loc,
		CallFlow: callFlow,
		Attrs:    attrs,
		Time:     time.Now(),
	})
}
