package telemetry

import (
	"os"
	"strings"

	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// serviceInstanceID identifies the process replica. Azure Container Apps sets
// CONTAINER_APP_REPLICA_NAME; other hosts fall back to HOSTNAME and then the
// OS host name. OTEL_RESOURCE_ATTRIBUTES can still override it.
func serviceInstanceID(getenv func(string) string) string {
	if id := firstNonEmpty(getenv("CONTAINER_APP_REPLICA_NAME"), getenv("HOSTNAME")); id != "" {
		return id
	}
	host, err := os.Hostname()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(host)
}

// metricSelectorOptions applies the OpenTelemetry specification variables
// OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE (cumulative, delta,
// lowmemory) and OTEL_EXPORTER_OTLP_METRICS_DEFAULT_HISTOGRAM_AGGREGATION
// (explicit_bucket_histogram, base2_exponential_bucket_histogram), which the Go
// OTLP exporter does not read itself. Unknown values are logged and ignored.
func metricSelectorOptions(getenv func(string) string) []otlpmetrichttp.Option {
	var options []otlpmetrichttp.Option
	switch preference := strings.ToLower(strings.TrimSpace(getenv("OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE"))); preference {
	case "", "cumulative":
	case "delta":
		options = append(options, otlpmetrichttp.WithTemporalitySelector(deltaTemporality))
	case "lowmemory":
		options = append(options, otlpmetrichttp.WithTemporalitySelector(lowMemoryTemporality))
	default:
		setupLog.Printf("ignoring unsupported metrics temporality preference")
	}
	switch aggregation := strings.ToLower(strings.TrimSpace(getenv("OTEL_EXPORTER_OTLP_METRICS_DEFAULT_HISTOGRAM_AGGREGATION"))); aggregation {
	case "", "explicit_bucket_histogram":
	case "base2_exponential_bucket_histogram":
		options = append(options, otlpmetrichttp.WithAggregationSelector(exponentialHistogramAggregation))
	default:
		setupLog.Printf("ignoring unsupported default histogram aggregation")
	}
	return options
}

func deltaTemporality(kind sdkmetric.InstrumentKind) metricdata.Temporality {
	switch kind {
	case sdkmetric.InstrumentKindUpDownCounter, sdkmetric.InstrumentKindObservableUpDownCounter:
		return metricdata.CumulativeTemporality
	}
	return metricdata.DeltaTemporality
}

func lowMemoryTemporality(kind sdkmetric.InstrumentKind) metricdata.Temporality {
	switch kind {
	case sdkmetric.InstrumentKindCounter, sdkmetric.InstrumentKindHistogram:
		return metricdata.DeltaTemporality
	}
	return metricdata.CumulativeTemporality
}

func exponentialHistogramAggregation(kind sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	if kind == sdkmetric.InstrumentKindHistogram {
		return sdkmetric.AggregationBase2ExponentialHistogram{MaxSize: 160, MaxScale: 20}
	}
	return sdkmetric.DefaultAggregationSelector(kind)
}
