package ingest

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const (
	metricRunCount    = "cao_dashboard.ingest.run.count"
	metricRunDuration = "cao_dashboard.ingest.run.duration"
)

// recordRun emits unsampled run outcomes so alerts do not depend on whether
// the trace sampler kept the run span. Only a fixed mode and outcome are
// recorded, never paths, revisions or error text.
func recordRun(ctx context.Context, mode string, started time.Time, err error) {
	outcome := "success"
	if err != nil {
		outcome = "failure"
	}
	attributes := metric.WithAttributes(
		attribute.String("cao_dashboard.ingest.mode", mode),
		attribute.String("cao_dashboard.ingest.outcome", outcome),
	)
	meter := otel.Meter("github.com/githubnext/gh-cao/server/ingest")
	if counter, meterErr := meter.Int64Counter(metricRunCount,
		metric.WithUnit("{run}"), metric.WithDescription("Snapshot ingestion runs by mode and outcome")); meterErr == nil {
		counter.Add(ctx, 1, attributes)
	}
	if histogram, meterErr := meter.Float64Histogram(metricRunDuration,
		metric.WithUnit("s"), metric.WithDescription("Snapshot ingestion run duration")); meterErr == nil {
		histogram.Record(ctx, time.Since(started).Seconds(), attributes)
	}
}
