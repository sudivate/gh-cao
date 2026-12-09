package server

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/githubnext/gh-cao/server/internal/dashboardstore"
)

const (
	metricOperationalUp = "cao_dashboard.health.operational.up"
	metricDataAvailable = "cao_dashboard.health.data.available"
	metricDataAge       = "cao_dashboard.data.age"
	healthPollTimeout   = 3 * time.Second
)

// publicationStateReader reads the publication header without row counts.
type publicationStateReader interface {
	PublicationState(context.Context) (dashboardstore.State, error)
}

// registerHealthTelemetry exports readiness and data freshness as gauges on
// each metric collection. Gauges carry no attributes beyond the resource, and
// data age is omitted rather than guessed when no publication is readable.
func (a *App) registerHealthTelemetry() (metric.Registration, error) {
	meter := otel.Meter("github.com/githubnext/gh-cao/server")
	operationalUp, err := meter.Int64ObservableGauge(metricOperationalUp,
		metric.WithDescription("1 when the operational store answers a health ping, otherwise 0"))
	if err != nil {
		return nil, err
	}
	dataAvailable, err := meter.Int64ObservableGauge(metricDataAvailable,
		metric.WithDescription("1 when an active canonical publication is readable, otherwise 0"))
	if err != nil {
		return nil, err
	}
	dataAge, err := meter.Float64ObservableGauge(metricDataAge, metric.WithUnit("s"),
		metric.WithDescription("Seconds since the active canonical publication was evaluated"))
	if err != nil {
		return nil, err
	}
	return meter.RegisterCallback(func(ctx context.Context, observer metric.Observer) error {
		ctx, cancel := context.WithTimeout(ctx, healthPollTimeout)
		defer cancel()
		up := int64(0)
		if a.services.Health != nil && a.services.Health.Ping(ctx) == nil {
			up = 1
		}
		observer.ObserveInt64(operationalUp, up)
		reader, ok := a.database.(publicationStateReader)
		if !ok {
			return nil
		}
		available := int64(0)
		if state, stateErr := reader.PublicationState(ctx); stateErr == nil && state.Ready {
			available = 1
			// Snapshots without an evaluation time store the Unix epoch.
			if state.EvaluatedAt.Unix() > 0 {
				observer.ObserveFloat64(dataAge, time.Since(state.EvaluatedAt).Seconds())
			}
		}
		observer.ObserveInt64(dataAvailable, available)
		return nil
	}, operationalUp, dataAvailable, dataAge)
}
