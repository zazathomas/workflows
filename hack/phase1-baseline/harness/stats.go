package harness

import (
	"math"
	"slices"
)

// Distribution summarizes samples of one metric. The percentiles are
// nearest-rank, and the standard deviation is over every sample.
type Distribution struct {
	// Samples is how many values were summarized.
	Samples int     `json:"samples"`
	Mean    float64 `json:"mean"`
	Stdev   float64 `json:"stdev"`
	// CV is the standard deviation over the mean: how much the samples
	// vary relative to their size. It is zero when the mean is.
	CV  float64 `json:"cv"`
	Min float64 `json:"min"`
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
	Max float64 `json:"max"`
}

// Summarize returns the distribution of samples, which are not empty.
func Summarize(samples []float64) Distribution {
	if len(samples) == 0 {
		return Distribution{}
	}
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	d := Distribution{Samples: len(samples), Mean: mean(sorted)}
	for _, sample := range sorted {
		d.Stdev += (sample - d.Mean) * (sample - d.Mean)
	}
	d.Stdev = math.Sqrt(d.Stdev / float64(len(sorted)))
	if d.Mean != 0 {
		d.CV = d.Stdev / math.Abs(d.Mean)
	}
	d.Min, d.P50, d.P95, d.P99, d.Max = sorted[0], quantile(sorted, 0.50), quantile(sorted, 0.95), quantile(sorted, 0.99), sorted[len(sorted)-1]
	return d
}

// quantile returns the nearest-rank quantile of sorted samples.
func quantile(sorted []float64, q float64) float64 {
	rank := int(math.Ceil(q * float64(len(sorted))))
	return sorted[min(max(rank, 1), len(sorted))-1]
}
