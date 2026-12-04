package otel_test

import (
	"context"
	"log/slog"
	"runtime/debug"
	"testing"

	logging "github.com/david-aggeler/keel/log"
	logotel "github.com/david-aggeler/keel/log/otel"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

type captureExporter struct {
	records []sdklog.Record
}

func (e *captureExporter) Export(_ context.Context, records []sdklog.Record) error {
	for _, record := range records {
		e.records = append(e.records, record.Clone())
	}
	return nil
}

func (e *captureExporter) ForceFlush(context.Context) error { return nil }

func (e *captureExporter) Shutdown(context.Context) error { return nil }

// DHF-TEST: keel/requirement-196
func TestHandlerBoundsCyclicAnyValue(t *testing.T) {
	oldMaxStack := debug.SetMaxStack(64 << 20)
	defer debug.SetMaxStack(oldMaxStack)

	value := map[string]any{}
	value["self"] = value

	got := exportAnyValue(t, value)
	depth, hasMarker := valueDepthAndMarker(got)
	if depth > 100 {
		t.Fatalf("attribute depth = %d, want at most 100", depth)
	}
	if !hasMarker {
		t.Fatalf("attribute = %v, want %q marker", got.AsInterface(), "<max-depth-exceeded>")
	}
}

// DHF-TEST: keel/requirement-196
func TestHandlerBoundsDeeplyNestedAnyValue(t *testing.T) {
	var value any = "leaf"
	for range 150 {
		value = []any{value}
	}

	got := exportAnyValue(t, value)
	depth, hasMarker := valueDepthAndMarker(got)
	if depth > 100 {
		t.Fatalf("attribute depth = %d, want at most 100", depth)
	}
	if !hasMarker {
		t.Fatalf("attribute = %v, want %q marker", got.AsInterface(), "<max-depth-exceeded>")
	}
}

// DHF-TEST: keel/requirement-196
func TestHandlerPreservesNormalNestedAnyValue(t *testing.T) {
	got := exportAnyValue(t, map[string]any{
		"a": 1,
		"b": []any{"x", true},
	})

	if got.Type() != attribute.MAP {
		t.Fatalf("attribute type = %v, want MAP", got.Type())
	}
	if got := len(got.AsMap()); got != 2 {
		t.Fatalf("attribute map length = %d, want 2", got)
	}
	values := make(map[string]attribute.Value)
	for _, kv := range got.AsMap() {
		values[string(kv.Key)] = kv.Value
	}
	if got := values["a"]; got.Type() != attribute.INT64 || got.AsInt64() != 1 {
		t.Fatalf("attribute a = %v, want integer 1", got.AsInterface())
	}
	b := values["b"]
	if b.Type() != attribute.SLICE || len(b.AsSlice()) != 2 {
		t.Fatalf("attribute b = %v, want [x true]", b.AsInterface())
	}
	if got := b.AsSlice()[0]; got.Type() != attribute.STRING || got.AsString() != "x" {
		t.Fatalf("attribute b[0] = %v, want x", got.AsInterface())
	}
	if got := b.AsSlice()[1]; got.Type() != attribute.BOOL || !got.AsBool() {
		t.Fatalf("attribute b[1] = %v, want true", got.AsInterface())
	}
	if _, hasMarker := valueDepthAndMarker(got); hasMarker {
		t.Fatalf("attribute = %v, unexpectedly contains %q", got.AsInterface(), "<max-depth-exceeded>")
	}
}

func exportAnyValue(t *testing.T, value any) attribute.Value {
	t.Helper()

	exporter := &captureExporter{}
	handler, shutdown, err := logotel.NewHandler(context.Background(), logotel.Config{Exporter: exporter})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	logger, err := logging.New(logging.Config{
		Console:  logging.ConsoleNone,
		Handlers: []slog.Handler{handler},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	logger.Info("sent", slog.Any("v", value))
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if len(exporter.records) != 1 {
		t.Fatalf("exported records = %d, want 1", len(exporter.records))
	}

	var got attribute.Value
	found := false
	exporter.records[0].WalkAttributes(func(kv attribute.KeyValue) bool {
		if kv.Key == "v" {
			got = kv.Value
			found = true
			return false
		}
		return true
	})
	if !found {
		t.Fatal("exported record has no v attribute")
	}
	return got
}

func valueDepthAndMarker(value attribute.Value) (int, bool) {
	switch value.Type() {
	case attribute.STRING:
		return 1, value.AsString() == "<max-depth-exceeded>"
	case attribute.SLICE:
		maxDepth := 1
		hasMarker := false
		for _, child := range value.AsSlice() {
			depth, marker := valueDepthAndMarker(child)
			maxDepth = max(maxDepth, depth+1)
			hasMarker = hasMarker || marker
		}
		return maxDepth, hasMarker
	case attribute.MAP:
		maxDepth := 1
		hasMarker := false
		for _, child := range value.AsMap() {
			depth, marker := valueDepthAndMarker(child.Value)
			maxDepth = max(maxDepth, depth+1)
			hasMarker = hasMarker || marker
		}
		return maxDepth, hasMarker
	default:
		return 1, false
	}
}

// DHF-TEST: keel/requirement-22
func TestHandlerExportsResourceAndActiveSpanCorrelation(t *testing.T) {
	ctx := context.Background()
	exporter := &captureExporter{}
	handler, shutdown, err := logotel.NewHandler(ctx, logotel.Config{
		ServiceName: "svc",
		Exporter:    exporter,
		Resource: resource.NewWithAttributes(
			"",
			attribute.String("deployment.environment", "test"),
		),
	})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	t.Cleanup(func() {
		if err := shutdown(context.Background()); err != nil {
			t.Fatalf("shutdown: %v", err)
		}
	})

	tracerProvider := sdktrace.NewTracerProvider()
	defer func() { _ = tracerProvider.Shutdown(context.Background()) }()
	otel.SetTracerProvider(tracerProvider)
	spanCtx, span := tracerProvider.Tracer("keel/log/otel-test").Start(ctx, "operation")
	defer span.End()

	logger, err := logging.New(logging.Config{
		Service:  "svc",
		Console:  logging.ConsoleNone,
		Handlers: []slog.Handler{handler},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	logger.InfoContext(spanCtx, "sent", "answer", 42)

	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown flush: %v", err)
	}
	if len(exporter.records) != 1 {
		t.Fatalf("exported records = %d, want 1", len(exporter.records))
	}
	record := exporter.records[0]
	if got := record.TraceID(); got != span.SpanContext().TraceID() {
		t.Fatalf("trace_id = %s, want %s", got, span.SpanContext().TraceID())
	}
	if got := record.SpanID(); got != span.SpanContext().SpanID() {
		t.Fatalf("span_id = %s, want %s", got, span.SpanContext().SpanID())
	}
	serviceName, ok := record.Resource().Set().Value(attribute.Key("service.name"))
	if !ok || serviceName.AsString() != "svc" {
		t.Fatalf("service.name = %q (ok=%v), want svc", serviceName.AsString(), ok)
	}
	environment, ok := record.Resource().Set().Value(attribute.Key("deployment.environment"))
	if !ok || environment.AsString() != "test" {
		t.Fatalf("deployment.environment = %q (ok=%v), want test", environment.AsString(), ok)
	}
}

// DHF-TEST: keel/requirement-11, keel/requirement-22
func TestNewHandlerBuildsDefaultHTTPExporterWithOptions(t *testing.T) {
	handler, shutdown, err := logotel.NewHandler(context.Background(), logotel.Config{
		Endpoint: "http://127.0.0.1:4318",
		Insecure: true,
		Headers:  map[string]string{"x-test": "1"},
	})
	if err != nil {
		t.Fatalf("NewHandler with HTTP exporter options: %v", err)
	}
	if handler == nil || shutdown == nil {
		t.Fatalf("NewHandler returned handler=%v shutdown nil=%v", handler, shutdown == nil)
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
}
