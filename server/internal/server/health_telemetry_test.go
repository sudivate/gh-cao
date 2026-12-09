package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/githubnext/gh-cao/server/internal/dashboardstore"
	"github.com/githubnext/gh-cao/server/internal/operational"
)

type healthProbeStub struct{ err error }

func (p healthProbeStub) Ping(context.Context) error { return p.err }

func (p healthProbeStub) Health(context.Context) (operational.Health, error) {
	return operational.Health{}, p.err
}

type publicationStoreStub struct {
	dashboardstore.Store
	state dashboardstore.State
	err   error
}

func (s publicationStoreStub) PublicationState(context.Context) (dashboardstore.State, error) {
	return s.state, s.err
}

func collectHealthGauges(t *testing.T, app *App) map[string]float64 {
	t.Helper()
	previous := otel.GetMeterProvider()
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	otel.SetMeterProvider(provider)
	t.Cleanup(func() {
		_ = provider.Shutdown(context.Background())
		otel.SetMeterProvider(previous)
	})
	registration, err := app.registerHealthTelemetry()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = registration.Unregister() }()
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &collected); err != nil {
		t.Fatal(err)
	}
	values := map[string]float64{}
	for _, scope := range collected.ScopeMetrics {
		for _, item := range scope.Metrics {
			switch data := item.Data.(type) {
			case metricdata.Gauge[int64]:
				for _, point := range data.DataPoints {
					if len(point.Attributes.ToSlice()) != 0 {
						t.Fatalf("%s carries attributes", item.Name)
					}
					values[item.Name] = float64(point.Value)
				}
			case metricdata.Gauge[float64]:
				for _, point := range data.DataPoints {
					values[item.Name] = point.Value
				}
			}
		}
	}
	return values
}

func TestHealthTelemetryReportsReadinessAndFreshness(t *testing.T) {
	evaluated := time.Now().Add(-90 * time.Second)
	values := collectHealthGauges(t, &App{
		services: operational.OperationalServices{Health: healthProbeStub{}},
		database: publicationStoreStub{state: dashboardstore.State{Ready: true, Revision: 3, EvaluatedAt: evaluated}},
	})
	if values[metricOperationalUp] != 1 || values[metricDataAvailable] != 1 {
		t.Fatalf("gauges = %v", values)
	}
	if age := values[metricDataAge]; age < 89 || age > 120 {
		t.Fatalf("data age = %v", age)
	}
}

func TestHealthTelemetryReportsFailuresWithoutInventingAge(t *testing.T) {
	values := collectHealthGauges(t, &App{
		services: operational.OperationalServices{Health: healthProbeStub{err: errors.New("down")}},
		database: publicationStoreStub{err: errors.New("unavailable")},
	})
	if values[metricOperationalUp] != 0 || values[metricDataAvailable] != 0 {
		t.Fatalf("gauges = %v", values)
	}
	if _, ok := values[metricDataAge]; ok {
		t.Fatal("data age reported without a readable publication")
	}
}

func TestHealthTelemetryOmitsAgeWithoutEvaluationTime(t *testing.T) {
	values := collectHealthGauges(t, &App{
		services: operational.OperationalServices{Health: healthProbeStub{}},
		database: publicationStoreStub{state: dashboardstore.State{Ready: true, Revision: 1, EvaluatedAt: time.Unix(0, 0).UTC()}},
	})
	if values[metricDataAvailable] != 1 {
		t.Fatalf("gauges = %v", values)
	}
	if _, ok := values[metricDataAge]; ok {
		t.Fatal("data age reported for an epoch evaluation time")
	}
}

func TestHealthTelemetrySkipsDataGaugesWithoutPublicationReader(t *testing.T) {
	values := collectHealthGauges(t, &App{})
	if values[metricOperationalUp] != 0 {
		t.Fatalf("gauges = %v", values)
	}
	if _, ok := values[metricDataAvailable]; ok {
		t.Fatal("data availability reported without a publication reader")
	}
}
