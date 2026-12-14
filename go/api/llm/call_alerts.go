package llm

import "context"

type callAlertsKey struct{}

// DeferCallAlerts collects alerts for a synchronous model call and its fallback.
// Call finish with true to discard alerts after recovery. Unrecovered nested
// scopes forward their alerts to the enclosing scope (ChenWeb#117).
func DeferCallAlerts(ctx context.Context) (context.Context, func(recovered bool)) {
	parent := ctx
	var alerts []func()
	ctx = context.WithValue(ctx, callAlertsKey{}, func(emit func()) {
		alerts = append(alerts, emit)
	})
	return ctx, func(recovered bool) {
		if !recovered {
			for _, emit := range alerts {
				ReportCallAlert(parent, emit)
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
