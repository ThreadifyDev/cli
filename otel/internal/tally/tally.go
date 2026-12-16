package tally

import (
	"sync"
	"time"

	"github.com/ThreadifyDev/cli/otel/internal/policy"
)

type opBucket struct {
	spanCount       int64
	traceCount      int64
	marked          bool
	defaultStepName string
	attrCounts      map[string]int64
	firstSeenAt     time.Time
	lastSeenAt      time.Time
}

// Store keeps a bounded in-memory rolling 24h tally of observed (service, operation)
// pairs and attribute names (never attribute values).
type Store struct {
	mu          sync.RWMutex
	windowHours int
	now         func() time.Time
	buckets     map[time.Time]map[policy.OperationKey]*opBucket
	knownOps    map[policy.OperationKey]struct{}
}

// NewStore creates a bounded rolling-window tally store (defaults to 24h).
func NewStore(windowHours int) *Store {
	if windowHours <= 0 {
		windowHours = policy.DefaultWindowHours
	}
	return &Store{
		windowHours: windowHours,
		now:         func() time.Time { return time.Now().UTC() },
		buckets:     make(map[time.Time]map[policy.OperationKey]*opBucket),
		knownOps:    make(map[policy.OperationKey]struct{}),
	}
}

// Record merges a batch of tally deltas into the current hourly bucket.
func (s *Store) Record(deltas []policy.TallyDelta) {
	if s == nil || len(deltas) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	s.pruneLocked(now)

	for _, d := range deltas {
		s.recordDeltaLocked(d, now)
	}
}

func (s *Store) recordDeltaLocked(d policy.TallyDelta, now time.Time) {
	if d.Service == "" || d.Operation == "" {
		return
	}
	ts := d.LastSeenAt.UTC()
	if ts.IsZero() {
		ts = now
	}
	key := policy.OperationKey{Service: d.Service, Operation: d.Operation}
	if _, exists := s.knownOps[key]; !exists && len(s.knownOps) >= policy.MaxOperationsPerTeam {
		return
	}
	s.knownOps[key] = struct{}{}

	b := s.getOrCreateBucketLocked(ts.Truncate(time.Hour), key, ts)
	b.mergeDelta(d, ts)
}

func (s *Store) getOrCreateBucketLocked(hour time.Time, key policy.OperationKey, ts time.Time) *opBucket {
	hourMap, ok := s.buckets[hour]
	if !ok {
		hourMap = make(map[policy.OperationKey]*opBucket)
		s.buckets[hour] = hourMap
	}
	b, ok := hourMap[key]
	if !ok {
		b = &opBucket{
			attrCounts:  make(map[string]int64),
			firstSeenAt: ts,
			lastSeenAt:  ts,
		}
		hourMap[key] = b
	}
	return b
}

func (b *opBucket) mergeDelta(d policy.TallyDelta, ts time.Time) {
	b.spanCount += d.SpanCount
	b.traceCount += d.TraceCount
	if d.Marked {
		b.marked = true
	}
	if d.DefaultStepName != "" {
		b.defaultStepName = d.DefaultStepName
	}
	if ts.Before(b.firstSeenAt) {
		b.firstSeenAt = ts
	}
	if ts.After(b.lastSeenAt) {
		b.lastSeenAt = ts
	}
	mergeAttrCounts(b.attrCounts, d.AttributeCounts)
}

// Snapshot aggregates observed operations across the active rolling window.
func (s *Store) Snapshot() []policy.ObservedOperation {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	now := s.now().UTC()
	s.pruneLocked(now)

	agg := make(map[policy.OperationKey]*policy.ObservedOperation)
	for _, hourMap := range s.buckets {
		for key, b := range hourMap {
			mergeBucketIntoObserved(agg, key, b)
		}
	}
	s.mu.Unlock()

	out := make([]policy.ObservedOperation, 0, len(agg))
	for _, obs := range agg {
		out = append(out, *obs)
	}
	return out
}

func mergeBucketIntoObserved(agg map[policy.OperationKey]*policy.ObservedOperation, key policy.OperationKey, b *opBucket) {
	obs, ok := agg[key]
	if !ok {
		fs := b.firstSeenAt
		ls := b.lastSeenAt
		obs = &policy.ObservedOperation{
			Service:         key.Service,
			Operation:       key.Operation,
			AttributeCounts: make(map[string]int64, len(b.attrCounts)),
			FirstSeenAt:     &fs,
			LastSeenAt:      &ls,
		}
		agg[key] = obs
	}
	obs.SpanCount += b.spanCount
	obs.TraceCount += b.traceCount
	if b.marked {
		obs.Marked = true
	}
	if b.defaultStepName != "" && (obs.DefaultStepName == "" || !b.lastSeenAt.Before(*obs.LastSeenAt)) {
		obs.DefaultStepName = b.defaultStepName
	}
	if b.firstSeenAt.Before(*obs.FirstSeenAt) {
		fs := b.firstSeenAt
		obs.FirstSeenAt = &fs
	}
	if b.lastSeenAt.After(*obs.LastSeenAt) {
		ls := b.lastSeenAt
		obs.LastSeenAt = &ls
	}
	mergeAttrCounts(obs.AttributeCounts, b.attrCounts)
}

func mergeAttrCounts(dst, src map[string]int64) {
	for attrName, cnt := range src {
		if _, seen := dst[attrName]; !seen && len(dst) >= policy.MaxAttributesPerOperation {
			continue
		}
		dst[attrName] += cnt
	}
}

func (s *Store) pruneLocked(now time.Time) {
	cutoff := now.Add(-time.Duration(s.windowHours) * time.Hour).Truncate(time.Hour)
	for hour := range s.buckets {
		if hour.Before(cutoff) {
			delete(s.buckets, hour)
		}
	}
	s.knownOps = make(map[policy.OperationKey]struct{})
	for _, hourMap := range s.buckets {
		for key := range hourMap {
			s.knownOps[key] = struct{}{}
		}
	}
}
