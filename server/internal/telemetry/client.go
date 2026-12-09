package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

// PeerServiceKey identifies the remote dependency of a client span with a
// caller-chosen, low-cardinality name such as "github".
const PeerServiceKey = attribute.Key("peer.service")

// ClientTransport wraps base with an OpenTelemetry client span and the
// http.client.request.duration metric for each outbound request. Unlike
// otelhttp's client instrumentation it never records url.full, the path, query
// string, headers or bodies: GitHub paths carry owner and repository names and
// OAuth queries can carry codes or tokens. Only the method, peer service,
// server address and port, response status and a bounded error type are
// recorded. It does not inject traceparent into requests to external services.
// A nil base uses http.DefaultTransport.
func ClientTransport(base http.RoundTripper, peerService string) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	if existing, ok := base.(*clientTransport); ok {
		return existing
	}
	return &clientTransport{base: base, peer: peerService}
}

type clientTransport struct {
	base   http.RoundTripper
	peer   string
	tracer trace.Tracer // nil uses the global tracer; set by tests
}

func (t *clientTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	method := request.Method
	if method == "" {
		method = http.MethodGet
	}
	host, port := requestServer(request)
	attrs := []attribute.KeyValue{
		semconv.HTTPRequestMethodKey.String(method),
		PeerServiceKey.String(t.peer),
		semconv.ServerAddress(host),
	}
	if port > 0 {
		attrs = append(attrs, semconv.ServerPort(port))
	}
	tracer := t.tracer
	if tracer == nil {
		tracer = Tracer()
	}
	ctx, span := tracer.Start(request.Context(), method+" "+t.peer,
		trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
	started := time.Now()
	response, err := t.base.RoundTrip(request.WithContext(ctx))
	elapsed := time.Since(started).Seconds()
	switch {
	case err != nil:
		errorType := ErrorType(err)
		attrs = append(attrs, semconv.ErrorTypeKey.String(errorType))
		span.SetAttributes(semconv.ErrorTypeKey.String(errorType))
		MarkSpanFailed(span, "HTTP request failed", err)
	default:
		attrs = append(attrs, semconv.HTTPResponseStatusCode(response.StatusCode))
		span.SetAttributes(semconv.HTTPResponseStatusCode(response.StatusCode))
		if response.StatusCode >= http.StatusBadRequest {
			statusType := strconv.Itoa(response.StatusCode)
			attrs = append(attrs, semconv.ErrorTypeKey.String(statusType))
			span.SetAttributes(semconv.ErrorTypeKey.String(statusType))
			span.SetStatus(codes.Error, "")
		}
	}
	span.End()
	clientDuration().Record(request.Context(), elapsed, metric.WithAttributes(attrs...))
	return response, err
}

func requestServer(request *http.Request) (string, int) {
	if request.URL == nil {
		return "", 0
	}
	host := request.URL.Hostname()
	if portText := request.URL.Port(); portText != "" {
		if port, err := strconv.Atoi(portText); err == nil {
			return host, port
		}
	}
	switch request.URL.Scheme {
	case "https":
		return host, 443
	case "http":
		return host, 80
	}
	return host, 0
}

// clientDuration is created once against the global delegating meter, so it
// follows whichever MeterProvider Setup installs later.
var clientDuration = sync.OnceValue(func() metric.Float64Histogram {
	histogram, err := otel.Meter(tracerName).Float64Histogram(
		"http.client.request.duration",
		metric.WithUnit("s"),
		metric.WithDescription("Duration of outbound HTTP client requests."),
	)
	if err != nil {
		setupLog.Printf("http client duration instrument unavailable")
	}
	return histogram
})

// MarkSpanFailed sets an error status with the caller's fixed, non-sensitive
// description and records an OpenTelemetry exception event so the failure is
// surfaced as an exception by backends such as Application Insights. The event
// carries only the Go type of the error (see ErrorType) and the description;
// the error message is never recorded because it can contain URLs, repository
// names, SQL or credentials.
func MarkSpanFailed(span trace.Span, description string, err error) {
	MarkSpanFailedAs(span, description, ErrorType(err))
}

// MarkSpanFailedAs is MarkSpanFailed for failures without a Go error, such as
// an incomplete outcome or HTTP status. exceptionType must be a bounded,
// non-sensitive value.
func MarkSpanFailedAs(span trace.Span, description, exceptionType string) {
	span.SetStatus(codes.Error, description)
	span.AddEvent("exception", trace.WithAttributes(
		semconv.ExceptionTypeKey.String(exceptionType),
		semconv.ExceptionMessageKey.String(description),
	))
}

// ErrorType returns a bounded, non-sensitive classification for err: the Go
// type of the innermost wrapped error, a timeout or cancellation marker, or
// "error" when err is nil or an untyped string error.
func ErrorType(err error) string {
	if err == nil {
		return "error"
	}
	var netErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	}
	for {
		next := errors.Unwrap(err)
		if next == nil {
			break
		}
		err = next
	}
	name := fmt.Sprintf("%T", err)
	if name == "*errors.errorString" || name == "*fmt.wrapError" {
		return "error"
	}
	return name
}
