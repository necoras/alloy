package convert_test

import (
	"context"
	"testing"

	"github.com/grafana/alloy/internal/component/otelcol/exporter/prometheus/internal/convert"
	"github.com/grafana/alloy/internal/util"
	"github.com/prometheus/prometheus/model/exemplar"
	"github.com/prometheus/prometheus/model/histogram"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/model/metadata"
	"github.com/prometheus/prometheus/storage"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

// nhcbTestAppender captures native histogram writes for assertion.
type nhcbTestAppender struct {
	histograms []nhcbHistogramSample
	samples    []nhcbFloatSample
	exemplars  []nhcbExemplarSample
}

type nhcbHistogramSample struct {
	Labels labels.Labels
	T      int64
	H      *histogram.Histogram
	FH     *histogram.FloatHistogram
}

type nhcbFloatSample struct {
	Labels labels.Labels
	T      int64
	V      float64
}

type nhcbExemplarSample struct {
	Labels   labels.Labels
	Exemplar exemplar.Exemplar
}

func (a *nhcbTestAppender) Append(ref storage.SeriesRef, l labels.Labels, t int64, v float64) (storage.SeriesRef, error) {
	a.samples = append(a.samples, nhcbFloatSample{Labels: l, T: t, V: v})
	return 0, nil
}

func (a *nhcbTestAppender) AppendExemplar(ref storage.SeriesRef, l labels.Labels, e exemplar.Exemplar) (storage.SeriesRef, error) {
	a.exemplars = append(a.exemplars, nhcbExemplarSample{Labels: l, Exemplar: e})
	return 0, nil
}

func (a *nhcbTestAppender) AppendHistogram(ref storage.SeriesRef, l labels.Labels, t int64, h *histogram.Histogram, fh *histogram.FloatHistogram) (storage.SeriesRef, error) {
	a.histograms = append(a.histograms, nhcbHistogramSample{Labels: l, T: t, H: h, FH: fh})
	return 0, nil
}

func (a *nhcbTestAppender) UpdateMetadata(ref storage.SeriesRef, l labels.Labels, m metadata.Metadata) (storage.SeriesRef, error) {
	return 0, nil
}

func (a *nhcbTestAppender) Commit() error   { return nil }
func (a *nhcbTestAppender) Rollback() error { return nil }
func (a *nhcbTestAppender) AppendSTZeroSample(ref storage.SeriesRef, l labels.Labels, t, st int64) (storage.SeriesRef, error) {
	return 0, nil
}
func (a *nhcbTestAppender) AppendHistogramSTZeroSample(ref storage.SeriesRef, l labels.Labels, t, st int64, h *histogram.Histogram, fh *histogram.FloatHistogram) (storage.SeriesRef, error) {
	return 0, nil
}
func (a *nhcbTestAppender) SetOptions(o *storage.AppendOptions) {}

var _ storage.Appender = (*nhcbTestAppender)(nil)

type nhcbTestAppendable struct {
	appender *nhcbTestAppender
}

func (aa nhcbTestAppendable) Appender(context.Context) storage.Appender {
	return aa.appender
}

var _ storage.Appendable = nhcbTestAppendable{}

func TestConsumeHistogram_NHCB(t *testing.T) {
	input := `{
		"resource_metrics": [{
			"scope_metrics": [{
				"metrics": [{
					"name": "http_request_duration_seconds",
					"description": "HTTP request duration in seconds",
					"histogram": {
						"aggregation_temporality": 2,
						"data_points": [{
							"start_time_unix_nano": 1000000000,
							"time_unix_nano": 1000000000,
							"count": 44,
							"sum": 1.234,
							"bucket_counts": [0, 2, 5, 10, 15, 8, 3, 1, 0, 0, 0, 0],
							"explicit_bounds": [0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0]
						}]
					}
				}]
			}]
		}]
	}`

	decoder := &pmetric.JSONUnmarshaler{}
	payload, err := decoder.UnmarshalMetrics([]byte(input))
	require.NoError(t, err)

	app := &nhcbTestAppender{}
	l := util.TestLogger(t)
	conv := convert.New(l, nhcbTestAppendable{appender: app}, convert.Options{
		ConvertHistogramsToNHCB: true,
		HonorMetadata:          true,
	})
	require.NoError(t, conv.ConsumeMetrics(context.Background(), payload))

	// Should produce exactly one native histogram, no float samples.
	require.Len(t, app.histograms, 1, "expected exactly one native histogram sample")
	require.Empty(t, app.samples, "expected no float samples when NHCB is enabled")

	h := app.histograms[0].H
	require.NotNil(t, h, "expected integer histogram, not float histogram")

	// Verify schema is CustomBucketsSchema (-53).
	require.Equal(t, int32(-53), h.Schema, "schema should be CustomBucketsSchema (-53)")

	// Verify custom values match the explicit bounds.
	expectedBounds := []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0}
	require.Equal(t, expectedBounds, h.CustomValues, "custom values should match explicit bounds")

	// Verify count and sum are preserved.
	require.Equal(t, uint64(44), h.Count, "count should be preserved")
	require.Equal(t, 1.234, h.Sum, "sum should be preserved")

	// Verify the metric name label.
	require.Equal(t, "http_request_duration_seconds", app.histograms[0].Labels.Get("__name__"))
}

func TestConsumeHistogram_NHCB_DeltaDropped(t *testing.T) {
	input := `{
		"resource_metrics": [{
			"scope_metrics": [{
				"metrics": [{
					"name": "http_request_duration_seconds",
					"histogram": {
						"aggregation_temporality": 1,
						"data_points": [{
							"start_time_unix_nano": 1000000000,
							"time_unix_nano": 1000000000,
							"count": 10,
							"sum": 5.0,
							"bucket_counts": [2, 3, 5],
							"explicit_bounds": [0.5, 1.0]
						}]
					}
				}]
			}]
		}]
	}`

	decoder := &pmetric.JSONUnmarshaler{}
	payload, err := decoder.UnmarshalMetrics([]byte(input))
	require.NoError(t, err)

	app := &nhcbTestAppender{}
	l := util.TestLogger(t)
	conv := convert.New(l, nhcbTestAppendable{appender: app}, convert.Options{
		ConvertHistogramsToNHCB: true,
	})
	require.NoError(t, conv.ConsumeMetrics(context.Background(), payload))

	// Delta histograms should be dropped — no samples of any kind.
	require.Empty(t, app.histograms, "delta histograms should be dropped")
	require.Empty(t, app.samples, "delta histograms should produce no float samples")
}

func TestConsumeHistogram_NHCB_Disabled(t *testing.T) {
	input := `{
		"resource_metrics": [{
			"scope_metrics": [{
				"metrics": [{
					"name": "http_request_duration_seconds",
					"description": "HTTP request duration in seconds",
					"histogram": {
						"aggregation_temporality": 2,
						"data_points": [{
							"start_time_unix_nano": 1000000000,
							"time_unix_nano": 1000000000,
							"count": 10,
							"sum": 5.0,
							"bucket_counts": [2, 3, 5],
							"explicit_bounds": [0.5, 1.0]
						}]
					}
				}]
			}]
		}]
	}`

	decoder := &pmetric.JSONUnmarshaler{}
	payload, err := decoder.UnmarshalMetrics([]byte(input))
	require.NoError(t, err)

	app := &nhcbTestAppender{}
	l := util.TestLogger(t)
	conv := convert.New(l, nhcbTestAppendable{appender: app}, convert.Options{
		ConvertHistogramsToNHCB: false,
		HonorMetadata:          true,
	})
	require.NoError(t, conv.ConsumeMetrics(context.Background(), payload))

	// When disabled, should produce classic float series (bucket/sum/count), no native histograms.
	require.Empty(t, app.histograms, "should not produce native histograms when disabled")
	// Expected float samples: 2 bounds + 1 (+Inf bucket) + 1 (sum) + 1 (count) = 5
	require.Len(t, app.samples, 5, "should produce classic _bucket/_sum/_count float series")
}

func TestConsumeHistogram_NHCB_Exemplars(t *testing.T) {
	input := `{
		"resource_metrics": [{
			"scope_metrics": [{
				"metrics": [{
					"name": "http_request_duration_seconds",
					"description": "HTTP request duration in seconds",
					"histogram": {
						"aggregation_temporality": 2,
						"data_points": [{
							"start_time_unix_nano": 1000000000,
							"time_unix_nano": 1000000000,
							"count": 10,
							"sum": 5.0,
							"bucket_counts": [2, 3, 5],
							"explicit_bounds": [0.5, 1.0],
							"exemplars": [
								{
									"time_unix_nano": 1000000001,
									"as_double": 0.3,
									"span_id": "aaaaaaaaaaaaaaaa",
									"trace_id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
								}
							]
						}]
					}
				}]
			}]
		}]
	}`

	decoder := &pmetric.JSONUnmarshaler{}
	payload, err := decoder.UnmarshalMetrics([]byte(input))
	require.NoError(t, err)

	app := &nhcbTestAppender{}
	l := util.TestLogger(t)
	conv := convert.New(l, nhcbTestAppendable{appender: app}, convert.Options{
		ConvertHistogramsToNHCB: true,
		HonorMetadata:          true,
	})
	require.NoError(t, conv.ConsumeMetrics(context.Background(), payload))

	// Should produce a native histogram.
	require.Len(t, app.histograms, 1, "expected one native histogram")
	require.Equal(t, int32(-53), app.histograms[0].H.Schema)

	// Should also produce an exemplar for the histogram series.
	require.Len(t, app.exemplars, 1, "expected one exemplar")
	require.Equal(t, 0.3, app.exemplars[0].Exemplar.Value)
}
