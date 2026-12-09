// Package telemetrytest provides assertions shared by privacy-focused
// telemetry tests.
package telemetrytest

import (
	"slices"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// UnexpectedEvents returns the span events that are neither named in allowed
// nor a bounded failure event written by telemetry.MarkSpanFailed: an
// "exception" carrying exactly exception.type and an exception.message equal to
// the span's fixed status description. A stack trace or raw error message makes
// the event unexpected.
func UnexpectedEvents(events []sdktrace.Event, statusDescription string, allowed ...string) []sdktrace.Event {
	var unexpected []sdktrace.Event
	for _, event := range events {
		if slices.Contains(allowed, event.Name) || boundedException(event, statusDescription) {
			continue
		}
		unexpected = append(unexpected, event)
	}
	return unexpected
}

func boundedException(event sdktrace.Event, statusDescription string) bool {
	if event.Name != "exception" || len(event.Attributes) != 2 {
		return false
	}
	hasType := false
	for _, attr := range event.Attributes {
		switch attr.Key {
		case "exception.type":
			hasType = attr.Value.AsString() != ""
		case "exception.message":
			if attr.Value.AsString() != statusDescription {
				return false
			}
		default:
			return false
		}
	}
	return hasType
}
