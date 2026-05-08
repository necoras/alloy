package convert_test

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"testing"

	"github.com/grafana/alloy/internal/component/otelcol/exporter/prometheus/internal/convert"
	"github.com/grafana/alloy/internal/util"
	"github.com/prometheus/prometheus/model/histogram"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

// generateSortedUniqueBounds generates n sorted, positive, unique float64 values
// suitable for use as explicit histogram bucket boundaries.
func generateSortedUniqueBounds(rng *rand.Rand, n int) []float64 {
	seen := make(map[float64]struct{})
	bounds := make([]float64, 0, n)
	for len(bounds) < n {
		// Generate values in a reasonable range (0, 1000] with some precision.
		v := math.Round(rng.Float64()*1000*100) / 100 // two decimal places
		if v <= 0 {
			continue
		}
		if _, exists := seen[v]; exists {
			continue
		}
		seen[v] = struct{}{}
		bounds = append(bounds, v)
	}
	sort.Float64s(bounds)
	return bounds
}

// generateBucketCounts generates len(bounds)+1 random non-negative bucket counts
// and returns them along with the total count.
func generateBucketCounts(rng *rand.Rand, numBuckets int) ([]uint64, uint64) {
	counts := make([]uint64, numBuckets)
	var total uint64
	for i := range counts {
		c := uint64(rng.Intn(100))
		counts[i] = c
		total += c
	}
	return counts, total
}

// buildOTLPHistogramMetrics constructs a pmetric.Metrics payload with a single
// explicit bucket histogram data point using the given bounds, counts, sum, and count.
func buildOTLPHistogramMetrics(bounds []float64, bucketCounts []uint64, sum float64, count uint64) pmetric.Metrics {
	md := pmetric.NewMetrics()
	rm := md.ResourceMetrics().AppendEmpty()
	sm := rm.ScopeMetrics().AppendEmpty()
	m := sm.Metrics().AppendEmpty()
	m.SetName("property_test_histogram")
	m.SetDescription("histogram for property testing")
	m.SetEmptyHistogram()
	m.Histogram().SetAggregationTemporality(pmetric.AggregationTemporalityCumulative)

	dp := m.Histogram().DataPoints().AppendEmpty()
	dp.SetStartTimestamp(1_000_000_000)
	dp.SetTimestamp(1_000_000_000)
	dp.SetSum(sum)
	dp.SetCount(count)

	dp.ExplicitBounds().FromRaw(bounds)
	rawCounts := make([]uint64, len(bucketCounts))
	copy(rawCounts, bucketCounts)
	dp.BucketCounts().FromRaw(rawCounts)

	return md
}

// TestProperty_NHCB_PreservesCountAndSum verifies that for any valid OTLP explicit
// bucket histogram, the NHCB conversion preserves the Count and Sum values exactly.
func TestProperty_NHCB_PreservesCountAndSum(t *testing.T) {
	const iterations = 200

	for i := 0; i < iterations; i++ {
		rng := rand.New(rand.NewSource(int64(i)))

		// Generate random number of bounds between 1 and 20.
		numBounds := rng.Intn(20) + 1
		bounds := generateSortedUniqueBounds(rng, numBounds)

		// Generate bucket counts (len(bounds) + 1 buckets).
		bucketCounts, totalCount := generateBucketCounts(rng, numBounds+1)

		// Generate a random sum (can be any finite float).
		sum := rng.Float64() * 10000

		// Build the OTLP metrics payload.
		payload := buildOTLPHistogramMetrics(bounds, bucketCounts, sum, totalCount)

		// Run the conversion with NHCB enabled.
		app := &nhcbTestAppender{}
		l := util.TestLogger(t)
		conv := convert.New(l, nhcbTestAppendable{appender: app}, convert.Options{
			ConvertHistogramsToNHCB: true,
		})
		err := conv.ConsumeMetrics(context.Background(), payload)
		require.NoError(t, err, "iteration %d", i)

		// Assert exactly one native histogram was produced.
		require.Len(t, app.histograms, 1, "iteration %d: expected exactly one native histogram", i)

		sample := app.histograms[0]
		// At least one of H or FH should be non-nil.
		require.True(t, sample.H != nil || sample.FH != nil,
			"iteration %d: expected at least one histogram type to be non-nil", i)

		// Check count and sum preservation.
		if sample.H != nil {
			require.Equal(t, totalCount, sample.H.Count,
				fmt.Sprintf("iteration %d: Count mismatch (integer histogram)", i))
			require.Equal(t, sum, sample.H.Sum,
				fmt.Sprintf("iteration %d: Sum mismatch (integer histogram)", i))
		} else {
			require.Equal(t, totalCount, uint64(sample.FH.Count),
				fmt.Sprintf("iteration %d: Count mismatch (float histogram)", i))
			require.Equal(t, sum, sample.FH.Sum,
				fmt.Sprintf("iteration %d: Sum mismatch (float histogram)", i))
		}
	}
}

// TestProperty_NHCB_PreservesBucketBoundaries verifies that for any valid OTLP
// explicit bucket histogram, the NHCB conversion preserves the bucket boundaries
// exactly as CustomValues and uses the CustomBucketsSchema.
func TestProperty_NHCB_PreservesBucketBoundaries(t *testing.T) {
	const iterations = 200

	for i := 0; i < iterations; i++ {
		rng := rand.New(rand.NewSource(int64(i)))

		// Generate random number of bounds between 1 and 20.
		numBounds := rng.Intn(20) + 1
		bounds := generateSortedUniqueBounds(rng, numBounds)

		// Generate bucket counts (len(bounds) + 1 buckets).
		bucketCounts, totalCount := generateBucketCounts(rng, numBounds+1)

		sum := rng.Float64() * 10000

		payload := buildOTLPHistogramMetrics(bounds, bucketCounts, sum, totalCount)

		app := &nhcbTestAppender{}
		l := util.TestLogger(t)
		conv := convert.New(l, nhcbTestAppendable{appender: app}, convert.Options{
			ConvertHistogramsToNHCB: true,
		})
		err := conv.ConsumeMetrics(context.Background(), payload)
		require.NoError(t, err, "iteration %d", i)

		require.Len(t, app.histograms, 1, "iteration %d: expected exactly one native histogram", i)

		sample := app.histograms[0]
		require.True(t, sample.H != nil || sample.FH != nil,
			"iteration %d: expected at least one histogram type to be non-nil", i)

		if sample.H != nil {
			// Schema must be CustomBucketsSchema (-53).
			require.Equal(t, int32(-53), sample.H.Schema,
				fmt.Sprintf("iteration %d: Schema should be CustomBucketsSchema (-53)", i))
			// CustomValues must exactly match the input explicit bounds.
			require.Equal(t, bounds, sample.H.CustomValues,
				fmt.Sprintf("iteration %d: CustomValues should match explicit bounds", i))
		} else {
			require.Equal(t, int32(-53), sample.FH.Schema,
				fmt.Sprintf("iteration %d: Schema should be CustomBucketsSchema (-53)", i))
			require.Equal(t, bounds, sample.FH.CustomValues,
				fmt.Sprintf("iteration %d: CustomValues should match explicit bounds", i))
		}
	}
}

// sumIntHistogramBuckets decodes the delta-encoded positive bucket counts from
// a native histogram (using spans) and returns the total sum of all bucket populations.
func sumIntHistogramBuckets(spans []histogram.Span, deltas []int64) uint64 {
	var total uint64
	var current int64
	for _, d := range deltas {
		current += d
		total += uint64(current)
	}
	_ = spans // spans define which buckets are populated; deltas are already ordered by span
	return total
}

// sumFloatHistogramBuckets sums the absolute-encoded positive bucket counts from
// a float native histogram.
func sumFloatHistogramBuckets(spans []histogram.Span, buckets []float64) float64 {
	var total float64
	for _, b := range buckets {
		total += b
	}
	_ = spans
	return total
}

// TestProperty_NHCB_BucketCountsConsistency verifies that the sum of all positive
// bucket counts in the output native histogram equals the input's total Count.
func TestProperty_NHCB_BucketCountsConsistency(t *testing.T) {
	const iterations = 200

	for i := 0; i < iterations; i++ {
		rng := rand.New(rand.NewSource(int64(i)))

		numBounds := rng.Intn(20) + 1
		bounds := generateSortedUniqueBounds(rng, numBounds)
		bucketCounts, totalCount := generateBucketCounts(rng, numBounds+1)
		sum := rng.Float64() * 10000

		payload := buildOTLPHistogramMetrics(bounds, bucketCounts, sum, totalCount)

		app := &nhcbTestAppender{}
		l := util.TestLogger(t)
		conv := convert.New(l, nhcbTestAppendable{appender: app}, convert.Options{
			ConvertHistogramsToNHCB: true,
		})
		err := conv.ConsumeMetrics(context.Background(), payload)
		require.NoError(t, err, "iteration %d", i)

		require.Len(t, app.histograms, 1, "iteration %d: expected exactly one native histogram", i)

		sample := app.histograms[0]

		if sample.H != nil {
			// Decode delta-encoded positive buckets and sum them.
			bucketSum := sumIntHistogramBuckets(sample.H.PositiveSpans, sample.H.PositiveBuckets)
			require.Equal(t, totalCount, bucketSum,
				fmt.Sprintf("iteration %d: sum of positive bucket counts should equal total Count", i))
		} else {
			require.NotNil(t, sample.FH, "iteration %d: expected at least one histogram type", i)
			bucketSum := sumFloatHistogramBuckets(sample.FH.PositiveSpans, sample.FH.PositiveBuckets)
			require.Equal(t, float64(totalCount), bucketSum,
				fmt.Sprintf("iteration %d: sum of positive bucket counts should equal total Count", i))
		}
	}
}

// TestProperty_NHCB_DisabledProducesClassicSeries verifies that when NHCB conversion
// is disabled, the output consists of classic float series (one per bucket boundary,
// plus +Inf, _sum, and _count) and no native histogram samples.
func TestProperty_NHCB_DisabledProducesClassicSeries(t *testing.T) {
	const iterations = 200

	for i := 0; i < iterations; i++ {
		rng := rand.New(rand.NewSource(int64(i)))

		numBounds := rng.Intn(20) + 1
		bounds := generateSortedUniqueBounds(rng, numBounds)
		bucketCounts, totalCount := generateBucketCounts(rng, numBounds+1)
		sum := rng.Float64() * 10000

		payload := buildOTLPHistogramMetrics(bounds, bucketCounts, sum, totalCount)

		app := &nhcbTestAppender{}
		l := util.TestLogger(t)
		conv := convert.New(l, nhcbTestAppendable{appender: app}, convert.Options{
			ConvertHistogramsToNHCB: false,
		})
		err := conv.ConsumeMetrics(context.Background(), payload)
		require.NoError(t, err, "iteration %d", i)

		// No native histograms should be produced.
		require.Empty(t, app.histograms,
			fmt.Sprintf("iteration %d: should not produce native histograms when disabled", i))

		// Expected float samples: len(bounds) bucket boundaries + 1 (+Inf bucket) + 1 (_sum) + 1 (_count)
		expectedSamples := len(bounds) + 3
		require.Len(t, app.samples, expectedSamples,
			fmt.Sprintf("iteration %d: expected %d float series (bounds=%d + Inf + sum + count)", i, expectedSamples, len(bounds)))
	}
}
