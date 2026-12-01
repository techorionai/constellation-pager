package services

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/techorionai/constellation-pager/internal/domain"
	"github.com/techorionai/constellation-pager/internal/ports/alertstore"
	"github.com/techorionai/constellation-pager/internal/ports/notificationstore"
)

// registerMetrics registers the gauge of the open alerts. The callback reads the
// counts from the store at each collection. It observes each pair of status and
// severity, also a pair with no alert, so that a series falls to 0 and does not
// stay at its last value.
func registerMetrics(store alertstore.Store, notifications notificationstore.Store, log *slog.Logger) (metric.Registration, error) {
	meter := otel.GetMeterProvider().Meter(appName)
	g, err := meter.Int64ObservableGauge("constellation.pager.alerts.open",
		metric.WithUnit("{alert}"), metric.WithDescription("Number of open alerts, by status and severity."))
	if err != nil {
		return nil, fmt.Errorf("make the open alert gauge: %w", err)
	}
	due, err := meter.Int64ObservableGauge("constellation.pager.notifications.due",
		metric.WithUnit("{notification}"), metric.WithDescription("Number of notifications that are due to be sent."))
	if err != nil {
		return nil, fmt.Errorf("make the due notification gauge: %w", err)
	}
	reg, err := meter.RegisterCallback(func(ctx context.Context, obs metric.Observer) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if n, err := notifications.CountDue(ctx, time.Now()); err != nil {
			log.WarnContext(ctx, "the count of the due notifications failed", "error_type", fmt.Sprintf("%T", err))
		} else {
			obs.ObserveInt64(due, n)
		}
		counts, err := store.CountOpen(ctx)
		if err != nil {
			// A failed count gives no observation. The error must not stop the
			// collection of the other instruments.
			log.WarnContext(ctx, "the count of the open alerts failed", "error_type", fmt.Sprintf("%T", err))
			return nil
		}
		type key struct {
			st domain.Status
			sv domain.Severity
		}
		byKey := map[key]int64{}
		for _, c := range counts {
			byKey[key{c.Status, c.Severity}] = c.Count
		}
		for _, st := range []domain.Status{domain.StatusTriggered, domain.StatusAcknowledged} {
			for _, sv := range []domain.Severity{domain.SeverityCritical, domain.SeverityWarning, domain.SeverityInfo} {
				obs.ObserveInt64(g, byKey[key{st, sv}], metric.WithAttributes(
					attribute.String("status", string(st)), attribute.String("severity", string(sv))))
			}
		}
		return nil
	}, g, due)
	if err != nil {
		return nil, fmt.Errorf("register the open alert gauge: %w", err)
	}
	return reg, nil
}
