package observability

import (
	"sort"
	"sync"
	"time"
)

const ringCapacity = 3600 // 1-hour retention at 1-second resolution

// TimeSeriesSample is a single timestamped metric value.
type TimeSeriesSample struct {
	Timestamp time.Time
	Value     float64
}

// ring is a fixed-capacity circular buffer of TimeSeriesSample.
type ring struct {
	buf   [ringCapacity]TimeSeriesSample
	head  int // next write position
	count int // number of valid entries (≤ ringCapacity)
}

// add appends a sample to the ring, overwriting the oldest if full.
func (r *ring) add(s TimeSeriesSample) {
	r.buf[r.head] = s
	r.head = (r.head + 1) % ringCapacity
	if r.count < ringCapacity {
		r.count++
	}
}

// snapshot returns all valid samples in chronological order.
func (r *ring) snapshot() []TimeSeriesSample {
	if r.count == 0 {
		return []TimeSeriesSample{}
	}
	out := make([]TimeSeriesSample, r.count)
	start := (r.head - r.count + ringCapacity) % ringCapacity
	for i := 0; i < r.count; i++ {
		out[i] = r.buf[(start+i)%ringCapacity]
	}
	return out
}

// TimeSeriesBuffer stores recent metric samples in per-metric ring buffers.
// All methods are safe for concurrent use.
type TimeSeriesBuffer struct {
	mu    sync.RWMutex
	rings map[string]*ring
}

// NewTimeSeriesBuffer returns an initialised TimeSeriesBuffer.
func NewTimeSeriesBuffer() *TimeSeriesBuffer {
	return &TimeSeriesBuffer{
		rings: make(map[string]*ring),
	}
}

// Record stores a metric sample. If the ring for the given metric is full,
// the oldest sample is silently dropped.
func (tb *TimeSeriesBuffer) Record(metric string, value float64, ts time.Time) {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	r, ok := tb.rings[metric]
	if !ok {
		r = &ring{}
		tb.rings[metric] = r
	}
	r.add(TimeSeriesSample{Timestamp: ts, Value: value})
}

// Query returns all samples for the given metric whose timestamps fall within
// [latest-window, latest]. The returned slice is in chronological order.
// If the metric has no data, an empty (non-nil) slice is returned.
func (tb *TimeSeriesBuffer) Query(metric string, window time.Duration) []TimeSeriesSample {
	tb.mu.RLock()
	defer tb.mu.RUnlock()

	r, ok := tb.rings[metric]
	if !ok || r.count == 0 {
		return []TimeSeriesSample{}
	}

	all := r.snapshot()
	latest := all[len(all)-1].Timestamp
	cutoff := latest.Add(-window)

	// Binary-search for the first sample >= cutoff.
	idx := sort.Search(len(all), func(i int) bool {
		return !all[i].Timestamp.Before(cutoff)
	})
	return all[idx:]
}

// QueryBucketed returns aggregated (averaged) samples for the given metric.
// The time axis is divided into buckets of bucketSize starting from the oldest
// sample in the queried window. Each returned sample has the bucket's start
// time and the average value of all samples in that bucket.
func (tb *TimeSeriesBuffer) QueryBucketed(metric string, window time.Duration, bucketSize time.Duration) []TimeSeriesSample {
	samples := tb.Query(metric, window)
	if len(samples) == 0 {
		return []TimeSeriesSample{}
	}

	start := samples[0].Timestamp

	type accum struct {
		sum   float64
		count int
	}

	buckets := make(map[int]*accum) // bucket index -> accumulator
	for _, s := range samples {
		idx := int(s.Timestamp.Sub(start) / bucketSize)
		a, ok := buckets[idx]
		if !ok {
			a = &accum{}
			buckets[idx] = a
		}
		a.sum += s.Value
		a.count++
	}

	// Collect bucket indices and sort them.
	indices := make([]int, 0, len(buckets))
	for idx := range buckets {
		indices = append(indices, idx)
	}
	sort.Ints(indices)

	out := make([]TimeSeriesSample, len(indices))
	for i, idx := range indices {
		a := buckets[idx]
		out[i] = TimeSeriesSample{
			Timestamp: start.Add(time.Duration(idx) * bucketSize),
			Value:     a.sum / float64(a.count),
		}
	}
	return out
}

// Metrics returns the names of all metrics that have recorded samples.
func (tb *TimeSeriesBuffer) Metrics() []string {
	tb.mu.RLock()
	defer tb.mu.RUnlock()
	names := make([]string, 0, len(tb.rings))
	for k := range tb.rings {
		names = append(names, k)
	}
	return names
}
