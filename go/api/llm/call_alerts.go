package llm

import "context"

type callAlertsKey struct{}

// DeferCallAlerts collects alerts for a synchronous model call and its fallback.
// Call finish with true to discard the alerts when the fallback result is accepted.
func DeferCallAlerts(ctx context.Context) (context.Context, func(recovered bool)) {
	var alerts []func()
	ctx = context.WithValue(ctx, callAlertsKey{}, func(emit func()) {
		alerts = append(alerts, emit)
	})
	return ctx, func(recovered bool) {
		if !recovered {
			for _, emit := range alerts {
				emit()
			}
		}
		alerts = nil
	}
}

// ReportCallAlert emits a call diagnostic immediately unless a caller is waiting
// for the outcome of a fallback.
func ReportCallAlert(ctx context.Context, emit func()) {
	if collect, ok := ctx.Value(callAlertsKey{}).(func(func())); ok {
		collect(emit)
		return
	}
	emit()
}
