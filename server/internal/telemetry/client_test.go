package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// recordSpans returns a local tracer and recorder; the global provider is left
// untouched because it cannot be reset to its no-op delegate.
func recordSpans(t *testing.T) (trace.Tracer, *tracetest.SpanRecorder) {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	return sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)).Tracer("test"), recorder
}

func TestClientTransportRecordsOnlyBoundedAttributes(t *testing.T) {
	tracer, recorder := recordSpans(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("traceparent") != "" {
			t.Error("traceparent must not be injected into external requests")
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upstream.Close()

	transport := ClientTransport(nil, "github")
	if ClientTransport(transport, "other") != transport {
		t.Fatal("wrapping an instrumented transport must be idempotent")
	}
	request, _ := http.NewRequest(http.MethodGet, upstream.URL+"/repos/secret-owner/secret-repo?code=secret-code", nil)
	response, err := (&http.Client{Transport: &clientTransport{base: http.DefaultTransport, peer: "github", tracer: tracer}}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("spans = %d, want 1", len(spans))
	}
	span := spans[0]
	if span.Name() != "GET github" || span.SpanKind() != trace.SpanKindClient {
		t.Fatalf("span = %q kind %v", span.Name(), span.SpanKind())
	}
	if span.Status().Code != codes.Error {
		t.Fatalf("status = %v, want error for 404", span.Status().Code)
	}
	values := map[string]string{}
	for _, attr := range span.Attributes() {
		values[string(attr.Key)] = attr.Value.Emit()
		if strings.Contains(attr.Value.Emit(), "secret") {
			t.Fatalf("attribute %s leaked request path or query: %q", attr.Key, attr.Value.Emit())
		}
	}
	for key, want := range map[string]string{"http.request.method": "GET", "peer.service": "github", "http.response.status_code": "404", "error.type": "404", "server.address": "127.0.0.1"} {
		if values[key] != want {
			t.Errorf("%s = %q, want %q", key, values[key], want)
		}
	}
}

func TestClientTransportTransportFailureRecordsExceptionWithoutMessage(t *testing.T) {
	tracer, recorder := recordSpans(t)
	failing := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("dial https://token-abc@example.com: %w", context.Canceled)
	})
	request, _ := http.NewRequest(http.MethodPost, "https://api.github.com/app/installations/1/access_tokens", nil)
	if _, err := (&clientTransport{base: failing, peer: "github", tracer: tracer}).RoundTrip(request); err == nil {
		t.Fatal("expected error")
	}
	span := recorder.Ended()[0]
	assertNoSecret(t, span, "token-abc")
	if got := attributeValue(span, "error.type"); got != "canceled" {
		t.Fatalf("error.type = %q", got)
	}
	if got := attributeValue(span, "server.port"); got != "443" {
		t.Fatalf("server.port = %q", got)
	}
}

func TestMarkSpanFailedNeverRecordsErrorMessage(t *testing.T) {
	tracer, recorder := recordSpans(t)
	_, span := tracer.Start(context.Background(), "test")
	MarkSpanFailed(span, "query failed", errors.New("password=hunter2 for postgres://user@host"))
	span.End()
	ended := recorder.Ended()[0]
	if ended.Status().Code != codes.Error || ended.Status().Description != "query failed" {
		t.Fatalf("status = %+v", ended.Status())
	}
	assertNoSecret(t, ended, "hunter2")
	events := ended.Events()
	if len(events) != 1 || events[0].Name != "exception" {
		t.Fatalf("events = %+v", events)
	}
	found := map[string]string{}
	for _, attr := range events[0].Attributes {
		found[string(attr.Key)] = attr.Value.Emit()
	}
	if found["exception.type"] != "error" || found["exception.message"] != "query failed" {
		t.Fatalf("exception attributes = %+v", found)
	}
}

type typedError struct{}

func (typedError) Error() string { return "typed" }

type timeoutError struct{}

func (timeoutError) Error() string   { return "timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestErrorType(t *testing.T) {
	for name, test := range map[string]struct {
		err  error
		want string
	}{
		"nil":      {nil, "error"},
		"string":   {errors.New("x"), "error"},
		"wrapped":  {fmt.Errorf("outer: %w", typedError{}), "telemetry.typedError"},
		"canceled": {fmt.Errorf("x: %w", context.Canceled), "canceled"},
		"timeout":  {fmt.Errorf("x: %w", timeoutError{}), "timeout"},
	} {
		if got := ErrorType(test.err); got != test.want {
			t.Errorf("%s: ErrorType = %q, want %q", name, got, test.want)
		}
	}
}

func TestServiceInstanceIDPrecedence(t *testing.T) {
	env := map[string]string{"CONTAINER_APP_REPLICA_NAME": "replica-1", "HOSTNAME": "host-1"}
	getenv := func(key string) string { return env[key] }
	if got := serviceInstanceID(getenv); got != "replica-1" {
		t.Fatalf("got %q", got)
	}
	delete(env, "CONTAINER_APP_REPLICA_NAME")
	if got := serviceInstanceID(getenv); got != "host-1" {
		t.Fatalf("got %q", got)
	}
	delete(env, "HOSTNAME")
	if got := serviceInstanceID(getenv); got == "" {
		t.Fatal("expected OS host name fallback")
	}
}

func TestMetricSelectorOptions(t *testing.T) {
	for _, test := range []struct {
		temporality, aggregation string
		want                     int
	}{
		{"", "", 0},
		{"cumulative", "explicit_bucket_histogram", 0},
		{"DELTA", "", 1},
		{"lowmemory", "base2_exponential_bucket_histogram", 2},
		{"bogus", "bogus", 0},
	} {
		env := map[string]string{
			"OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE":        test.temporality,
			"OTEL_EXPORTER_OTLP_METRICS_DEFAULT_HISTOGRAM_AGGREGATION": test.aggregation,
		}
		if got := len(metricSelectorOptions(func(key string) string { return env[key] })); got != test.want {
			t.Errorf("%q/%q: options = %d, want %d", test.temporality, test.aggregation, got, test.want)
		}
	}
}

func TestTemporalitySelectors(t *testing.T) {
	for kind, want := range map[sdkmetric.InstrumentKind][2]metricdata.Temporality{
		sdkmetric.InstrumentKindCounter:                 {metricdata.DeltaTemporality, metricdata.DeltaTemporality},
		sdkmetric.InstrumentKindHistogram:               {metricdata.DeltaTemporality, metricdata.DeltaTemporality},
		sdkmetric.InstrumentKindObservableCounter:       {metricdata.DeltaTemporality, metricdata.CumulativeTemporality},
		sdkmetric.InstrumentKindUpDownCounter:           {metricdata.CumulativeTemporality, metricdata.CumulativeTemporality},
		sdkmetric.InstrumentKindObservableUpDownCounter: {metricdata.CumulativeTemporality, metricdata.CumulativeTemporality},
	} {
		if got := deltaTemporality(kind); got != want[0] {
			t.Errorf("delta(%v) = %v", kind, got)
		}
		if got := lowMemoryTemporality(kind); got != want[1] {
			t.Errorf("lowmemory(%v) = %v", kind, got)
		}
	}
	if _, ok := exponentialHistogramAggregation(sdkmetric.InstrumentKindHistogram).(sdkmetric.AggregationBase2ExponentialHistogram); !ok {
		t.Error("histograms must use exponential aggregation")
	}
	if _, ok := exponentialHistogramAggregation(sdkmetric.InstrumentKindCounter).(sdkmetric.AggregationBase2ExponentialHistogram); ok {
		t.Error("counters must keep default aggregation")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func attributeValue(span sdktrace.ReadOnlySpan, key string) string {
	for _, attr := range span.Attributes() {
		if string(attr.Key) == key {
			return attr.Value.Emit()
		}
	}
	return ""
}

func assertNoSecret(t *testing.T, span sdktrace.ReadOnlySpan, secret string) {
	t.Helper()
	check := func(value string) {
		if strings.Contains(value, secret) {
			t.Fatalf("span leaked %q: %q", secret, value)
		}
	}
	check(span.Name())
	check(span.Status().Description)
	for _, attr := range span.Attributes() {
		check(attr.Value.Emit())
	}
	for _, event := range span.Events() {
		for _, attr := range event.Attributes {
			check(attr.Value.Emit())
		}
	}
}
