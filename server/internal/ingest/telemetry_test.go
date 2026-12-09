package ingest

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestRecordRunCountsOutcomesWithoutErrorDetail(t *testing.T) {
	previous := otel.GetMeterProvider()
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	otel.SetMeterProvider(provider)
	t.Cleanup(func() {
		_ = provider.Shutdown(context.Background())
		otel.SetMeterProvider(previous)
	})
	recordRun(t.Context(), "snapshot", time.Now(), nil)
	recordRun(t.Context(), "run-bundles", time.Now(), errors.New("private-path"))

	var collected metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &collected); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int64{}
	sawDuration := false
	for _, scope := range collected.ScopeMetrics {
		for _, item := range scope.Metrics {
			switch data := item.Data.(type) {
			case metricdata.Sum[int64]:
				if item.Name != metricRunCount {
					continue
				}
				for _, point := range data.DataPoints {
					if point.Attributes.Len() != 2 {
						t.Fatalf("unexpected attributes %v", point.Attributes.ToSlice())
					}
					mode, _ := point.Attributes.Value(attribute.Key("cao_dashboard.ingest.mode"))
					outcome, _ := point.Attributes.Value(attribute.Key("cao_dashboard.ingest.outcome"))
					counts[mode.AsString()+"/"+outcome.AsString()] += point.Value
				}
			case metricdata.Histogram[float64]:
				sawDuration = sawDuration || item.Name == metricRunDuration
			}
		}
	}
	if counts["snapshot/success"] != 1 || counts["run-bundles/failure"] != 1 || len(counts) != 2 {
		t.Fatalf("counts = %v", counts)
	}
	if !sawDuration {
		t.Fatal("duration histogram missing")
	}
}
