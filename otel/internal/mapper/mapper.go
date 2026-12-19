package mapper

import (
	"container/list"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ThreadifyDev/cli/otel/internal/config"
	"github.com/ThreadifyDev/cli/otel/internal/policy"
	"github.com/ThreadifyDev/cli/otel/internal/tally"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

const (
	defaultTraceCacheMax = 10000
	defaultTraceCacheTTL = 10 * time.Minute
)

// SubStep mirrors Threadify's sub-step payload (derived from OTel span events).
type SubStep struct {
	Name       string         `json:"name"`
	Status     string         `json:"status"`
	Payload    map[string]any `json:"payload,omitempty"`
	RecordedAt string         `json:"recordedAt"`
}

// MappedStep is a normalized business step ready to forward to Threadify Engine.
type MappedStep struct {
	TraceID        string
	SpanID         string
	ThreadToken    string
	ThreadID       string
	ThreadKey      string
	Label          string
	RulebookName   string
	Role           string
	Tags           []string
	Refs           map[string]string
	StepName       string
	Status         string
	ServiceName    string
	IdempotencyKey string
	InvocationID   string
	StartedAt      string
	FinishedAt     string
	Context        map[string]string
	SubSteps       []SubStep
	CompleteThread bool
}

// BatchResult summarizes one OTLP export request evaluation.
type BatchResult struct {
	Steps        []MappedStep
	TotalSpans   int
	DroppedSpans int
}

// RequestOptions carries optional transport-level correlation metadata for one OTLP export request.
type RequestOptions struct {
	HeaderThreadKey string
}

type scopeThreadKey struct {
	attrs []string
	name  string
}

type traceKeyEntry struct {
	traceID   string
	threadKey string
	expiresAt time.Time
}

// Mapper evaluates OTLP trace batches against the compiled TOML policy, updates
// in-memory operation tallies, strips configured attributes, and maps kept spans
// into Threadify steps.
type Mapper struct {
	mu                sync.RWMutex
	cfg               config.Config
	compiled          *policy.CompiledTeamPolicy
	stripSet          map[string]struct{}
	serviceStripSets  map[string]map[string]struct{}
	serviceRefs       map[string]map[string]string
	serviceThreadKeys map[string]scopeThreadKey
	tally             *tally.Store
	now               func() time.Time
	traceCacheMu      sync.Mutex
	traceLRU          *list.List
	traceIndex        map[string]*list.Element
	traceMax          int
	traceTTL          time.Duration
}

// New constructs a Mapper with the given initial config, compiled policy, and tally store.
func New(cfg config.Config, compiled *policy.CompiledTeamPolicy, tallyStore *tally.Store) *Mapper {
	m := &Mapper{
		tally:      tallyStore,
		now:        func() time.Time { return time.Now().UTC() },
		traceLRU:   list.New(),
		traceIndex: make(map[string]*list.Element),
		traceMax:   defaultTraceCacheMax,
		traceTTL:   defaultTraceCacheTTL,
	}
	m.UpdatePolicy(cfg, compiled)
	return m
}

// UpdatePolicy hot-swaps the active config and compiled policy.
func (m *Mapper) UpdatePolicy(cfg config.Config, compiled *policy.CompiledTeamPolicy) {
	strip := buildStripSet(nil, cfg.StripAttributes)
	svcStrips, svcRefs := buildServiceOverrides(cfg, strip)
	svcThreadKeys := buildServiceThreadKeys(cfg)
	m.mu.Lock()
	m.cfg = cfg
	m.compiled = compiled
	m.stripSet = strip
	m.serviceStripSets = svcStrips
	m.serviceRefs = svcRefs
	m.serviceThreadKeys = svcThreadKeys
	m.mu.Unlock()
}

// UseThreadKeyHeader reports whether opt-in X-Threadify-Thread-Key correlation is enabled.
func (m *Mapper) UseThreadKeyHeader() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.UseThreadKeyHeader
}

func buildStripSet(base map[string]struct{}, extra []string) map[string]struct{} {
	out := make(map[string]struct{}, len(base)+len(extra))
	for k := range base {
		out[k] = struct{}{}
	}
	for _, k := range extra {
		if trimmed := strings.ToLower(strings.TrimSpace(k)); trimmed != "" {
			out[trimmed] = struct{}{}
		}
	}
	return out
}

func mergeStringMaps(base, override map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}

func buildServiceOverrides(cfg config.Config, baseStrip map[string]struct{}) (map[string]map[string]struct{}, map[string]map[string]string) {
	var svcStrips map[string]map[string]struct{}
	var svcRefs map[string]map[string]string
	for svc, sc := range cfg.Services {
		if len(sc.StripAttributes) > 0 {
			if svcStrips == nil {
				svcStrips = make(map[string]map[string]struct{}, len(cfg.Services))
			}
			svcStrips[svc] = buildStripSet(baseStrip, sc.StripAttributes)
		}
		if len(sc.Refs) > 0 {
			if svcRefs == nil {
				svcRefs = make(map[string]map[string]string, len(cfg.Services))
			}
			svcRefs[svc] = mergeStringMaps(cfg.Refs, sc.Refs)
		}
	}
	return svcStrips, svcRefs
}

func buildServiceThreadKeys(cfg config.Config) map[string]scopeThreadKey {
	var out map[string]scopeThreadKey
	for svc, sc := range cfg.Services {
		if len(sc.ThreadKeyAttributes) == 0 && sc.ThreadKeyName == "" {
			continue
		}
		if out == nil {
			out = make(map[string]scopeThreadKey, len(cfg.Services))
		}
		out[svc] = scopeThreadKey{
			attrs: append([]string(nil), sc.ThreadKeyAttributes...),
			name:  sc.ThreadKeyName,
		}
	}
	return out
}

// SnapshotConfig returns a copy of the active Config for admin inspection.
func (m *Mapper) SnapshotConfig() config.Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

type policySnapshot struct {
	cfg               config.Config
	compiled          *policy.CompiledTeamPolicy
	stripSet          map[string]struct{}
	serviceStripSets  map[string]map[string]struct{}
	serviceRefs       map[string]map[string]string
	serviceThreadKeys map[string]scopeThreadKey
}

func (s policySnapshot) stripSetFor(service string) map[string]struct{} {
	if custom, ok := s.serviceStripSets[service]; ok {
		return custom
	}
	return s.stripSet
}

func (s policySnapshot) refsFor(service string) map[string]string {
	if custom, ok := s.serviceRefs[service]; ok {
		return custom
	}
	return s.cfg.Refs
}

func (s policySnapshot) resolveConfiguredAttrKey(service string, attrs map[string]*commonpb.AnyValue) string {
	svcTK := s.serviceThreadKeys[service]
	if len(svcTK.attrs) > 0 {
		if k := resolveAttrKeyList(attrs, svcTK.attrs, firstNonEmpty(svcTK.name, s.cfg.ThreadKeyName)); k != "" {
			return k
		}
		return resolveAttrKeyList(attrs, s.cfg.ThreadKeyAttributes, s.cfg.ThreadKeyName)
	}
	return resolveAttrKeyList(attrs, s.cfg.ThreadKeyAttributes, firstNonEmpty(svcTK.name, s.cfg.ThreadKeyName))
}

func resolveAttrKeyList(attrs map[string]*commonpb.AnyValue, attrNames []string, keyName string) string {
	for _, attrName := range attrNames {
		if val := strings.TrimSpace(attrString(attrs, attrName)); val != "" {
			if formatted := policy.FormatThreadKeyWithName(keyName, attrName, val); formatted != "" {
				return formatted
			}
		}
	}
	return ""
}

func (m *Mapper) snapshotPolicy() policySnapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return policySnapshot{
		cfg:               m.cfg,
		compiled:          m.compiled,
		stripSet:          m.stripSet,
		serviceStripSets:  m.serviceStripSets,
		serviceRefs:       m.serviceRefs,
		serviceThreadKeys: m.serviceThreadKeys,
	}
}

type spanItem struct {
	span         *tracepb.Span
	scopeName    string
	resourceAttr map[string]*commonpb.AnyValue
	spanAttr     map[string]*commonpb.AnyValue
	mergedAttr   map[string]*commonpb.AnyValue
	stripSet     map[string]struct{}
	service      string
	operation    string
	defaultStep  string
	marked       bool
	attrNames    []string
	decision     policy.Decision
	traceID      string
	spanID       string
	explicitKey  string
}

type tallyAccumulator struct {
	deltas map[policy.OperationKey]*policy.TallyDelta
	traces map[policy.OperationKey]map[string]struct{}
}

func newTallyAccumulator() *tallyAccumulator {
	return &tallyAccumulator{
		deltas: make(map[policy.OperationKey]*policy.TallyDelta),
		traces: make(map[policy.OperationKey]map[string]struct{}),
	}
}

func (a *tallyAccumulator) add(it spanItem, now time.Time) {
	opKey := policy.OperationKey{Service: it.service, Operation: it.operation}
	delta, ok := a.deltas[opKey]
	if !ok {
		delta = &policy.TallyDelta{
			Service:         it.service,
			Operation:       it.operation,
			DefaultStepName: it.defaultStep,
			AttributeCounts: make(map[string]int64, len(it.attrNames)),
			LastSeenAt:      now,
		}
		a.deltas[opKey] = delta
		a.traces[opKey] = make(map[string]struct{})
	}
	delta.SpanCount++
	if it.traceID != "" {
		a.traces[opKey][it.traceID] = struct{}{}
	}
	if it.marked {
		delta.Marked = true
	}
	if it.defaultStep != "" {
		delta.DefaultStepName = it.defaultStep
	}
	for _, name := range it.attrNames {
		delta.AttributeCounts[name]++
	}
}

func (a *tallyAccumulator) flush(store *tally.Store) {
	if store == nil || len(a.deltas) == 0 {
		return
	}
	deltas := make([]policy.TallyDelta, 0, len(a.deltas))
	for k, d := range a.deltas {
		d.TraceCount = int64(len(a.traces[k]))
		deltas = append(deltas, *d)
	}
	store.Record(deltas)
}

// MapRequest evaluates every span in req, updates tallies, and returns matched steps.
func (m *Mapper) MapRequest(req *coltracepb.ExportTraceServiceRequest) BatchResult {
	return m.MapRequestWithOptions(req, RequestOptions{})
}

// MapRequestWithOptions evaluates every span in req with optional transport-level
// correlation metadata, updates tallies, and returns matched steps.
func (m *Mapper) MapRequestWithOptions(req *coltracepb.ExportTraceServiceRequest, opts RequestOptions) BatchResult {
	if req == nil {
		return BatchResult{}
	}

	snap := m.snapshotPolicy()
	now := m.now().UTC()
	headerKey := policy.FormatHeaderThreadKey(snap.cfg.ThreadKeyName, opts.HeaderThreadKey)

	items, traceExplicitKeys, acc := collectSpanItems(req, snap, now)
	acc.flush(m.tally)
	singleTraceKey := m.bindSingleTraceKeys(traceExplicitKeys, now)

	res := BatchResult{TotalSpans: len(items)}
	for _, it := range items {
		if !it.decision.Capture {
			res.DroppedSpans++
			continue
		}
		res.Steps = append(res.Steps, m.mapCapturedSpan(it, snap, singleTraceKey, headerKey, now))
	}
	return res
}

func collectSpanItems(req *coltracepb.ExportTraceServiceRequest, snap policySnapshot, now time.Time) ([]spanItem, map[string]map[string]struct{}, *tallyAccumulator) {
	var items []spanItem
	traceExplicitKeys := make(map[string]map[string]struct{})
	acc := newTallyAccumulator()

	for _, rs := range req.GetResourceSpans() {
		resAttr := kvMap(rs.GetResource().GetAttributes())
		for _, ss := range rs.GetScopeSpans() {
			scopeName := ss.GetScope().GetName()
			for _, sp := range ss.GetSpans() {
				if sp == nil {
					continue
				}
				it := buildSpanItem(sp, scopeName, resAttr, snap)
				acc.add(it, now)
				recordExplicitKey(traceExplicitKeys, it.traceID, it.explicitKey)
				items = append(items, it)
			}
		}
	}
	return items, traceExplicitKeys, acc
}

func buildSpanItem(sp *tracepb.Span, scopeName string, resAttr map[string]*commonpb.AnyValue, snap policySnapshot) spanItem {
	spanAttr := kvMap(sp.GetAttributes())
	merged := mergeAttrs(resAttr, spanAttr)

	service := extractServiceName(merged, scopeName)
	effectiveStrip := snap.stripSetFor(service)
	httpRoute := attrString(merged, "http.route")
	httpMethod := firstNonEmpty(attrString(merged, "http.request.method"), attrString(merged, "http.method"))
	operation := policy.OperationName(sp.GetName(), httpRoute, httpMethod)
	marked := isMarkedSpan(spanAttr, resAttr)
	defaultStep := firstNonEmpty(strings.TrimSpace(attrString(spanAttr, "threadify.step_name")), operation)
	attrNames := collectAttrNames(merged, effectiveStrip)

	traceID := hex.EncodeToString(sp.GetTraceId())
	spanID := hex.EncodeToString(sp.GetSpanId())
	decision := snap.compiled.Evaluate(service, operation, marked)
	explicitKey := resolveExplicitKey(service, merged, decision, snap)

	return spanItem{
		span:         sp,
		scopeName:    scopeName,
		resourceAttr: resAttr,
		spanAttr:     spanAttr,
		mergedAttr:   merged,
		stripSet:     effectiveStrip,
		service:      service,
		operation:    operation,
		defaultStep:  defaultStep,
		marked:       marked,
		attrNames:    attrNames,
		decision:     decision,
		traceID:      traceID,
		spanID:       spanID,
		explicitKey:  explicitKey,
	}
}

func recordExplicitKey(traceExplicitKeys map[string]map[string]struct{}, traceID, explicitKey string) {
	if traceID == "" || explicitKey == "" {
		return
	}
	if traceExplicitKeys[traceID] == nil {
		traceExplicitKeys[traceID] = make(map[string]struct{})
	}
	traceExplicitKeys[traceID][explicitKey] = struct{}{}
}

// Single-key traces bind traceID -> key in the local LRU so sibling spans follow it.
func (m *Mapper) bindSingleTraceKeys(traceExplicitKeys map[string]map[string]struct{}, now time.Time) map[string]string {
	singleTraceKey := make(map[string]string, len(traceExplicitKeys))
	for traceID, keys := range traceExplicitKeys {
		if len(keys) != 1 {
			continue
		}
		for k := range keys {
			singleTraceKey[traceID] = k
			m.putTraceKey(traceID, k, now)
		}
	}
	return singleTraceKey
}

func (m *Mapper) lookupTraceKey(traceID string, singleTraceKey map[string]string, now time.Time) (string, bool) {
	if traceID == "" {
		return "", false
	}
	if k, ok := singleTraceKey[traceID]; ok {
		return k, true
	}
	return m.getTraceKey(traceID, now)
}

func (m *Mapper) resolveThreadKey(it spanItem, threadToken, threadID string, singleTraceKey map[string]string, headerKey string, now time.Time) (string, bool) {
	if threadToken != "" || threadID != "" || it.explicitKey != "" {
		return it.explicitKey, false
	}
	if k, ok := m.lookupTraceKey(it.traceID, singleTraceKey, now); ok {
		return k, false
	}
	if headerKey != "" {
		return headerKey, false
	}
	if it.traceID == "" {
		return "", false
	}
	return "trace:" + it.traceID, true
}

// spanStatus records a span error as "error", as the SDKs do for exceptions.
// "failed" is reserved for outcomes the application reports as a business failure.
func spanStatus(span *tracepb.Span, ctxMap map[string]string) string {
	if span.GetStatus().GetCode() != tracepb.Status_STATUS_CODE_ERROR {
		return "success"
	}
	if msg := strings.TrimSpace(span.GetStatus().GetMessage()); msg != "" {
		ctxMap["error"] = msg
	}
	return "error"
}

func shouldCompleteThread(it spanItem, isDefaultTrace bool, rulebook string) bool {
	if strings.EqualFold(strings.TrimSpace(attrString(it.spanAttr, "threadify.run.complete")), "true") {
		return true
	}
	isRoot := len(it.span.GetParentSpanId()) == 0
	return isRoot && isDefaultTrace && rulebook == ""
}

func (m *Mapper) mapCapturedSpan(it spanItem, snap policySnapshot, singleTraceKey map[string]string, headerKey string, now time.Time) MappedStep {
	stepName := firstNonEmpty(it.decision.StepName, it.defaultStep)
	threadToken := strings.TrimSpace(attrString(it.mergedAttr, "threadify.thread_token"))
	threadID := strings.TrimSpace(attrString(it.mergedAttr, "threadify.thread_id"))
	threadKey, isDefaultTrace := m.resolveThreadKey(it, threadToken, threadID, singleTraceKey, headerKey, now)

	rulebook := firstNonEmpty(strings.TrimSpace(attrString(it.mergedAttr, "threadify.rulebook")), it.decision.Rulebook)
	label := firstNonEmpty(strings.TrimSpace(attrString(it.mergedAttr, "threadify.label")), it.operation)
	role := firstNonEmpty(strings.TrimSpace(attrString(it.mergedAttr, "threadify.role")), "owner")
	invocationID := strings.TrimSpace(attrString(it.mergedAttr, "threadify.invocation_id"))
	tags := extractTags(it.mergedAttr)

	refs := extractRefs(it.mergedAttr, snap.refsFor(it.service))
	if it.traceID != "" {
		if _, exists := refs["otel_trace_id"]; !exists {
			refs["otel_trace_id"] = it.traceID
		}
	}
	ctxMap := extractContext(it.mergedAttr, it.stripSet)
	subSteps := extractSubSteps(it.span.GetEvents(), it.stripSet, now)
	status := spanStatus(it.span, ctxMap)

	idempKey := ""
	if it.traceID != "" && it.spanID != "" {
		idempKey = fmt.Sprintf("otel:%s:%s", it.traceID, it.spanID)
	}

	return MappedStep{
		TraceID:        it.traceID,
		SpanID:         it.spanID,
		ThreadToken:    threadToken,
		ThreadID:       threadID,
		ThreadKey:      threadKey,
		Label:          label,
		RulebookName:   rulebook,
		Role:           role,
		Tags:           tags,
		Refs:           refs,
		StepName:       stepName,
		Status:         status,
		ServiceName:    it.service,
		IdempotencyKey: idempKey,
		InvocationID:   invocationID,
		StartedAt:      formatUnixNano(it.span.GetStartTimeUnixNano(), now),
		FinishedAt:     formatUnixNano(it.span.GetEndTimeUnixNano(), now),
		Context:        ctxMap,
		SubSteps:       subSteps,
		CompleteThread: shouldCompleteThread(it, isDefaultTrace, rulebook),
	}
}

func firstNonEmpty(primary, fallback string) string {
	if primary != "" {
		return primary
	}
	return fallback
}

func (m *Mapper) putTraceKey(traceID, threadKey string, now time.Time) {
	m.traceCacheMu.Lock()
	defer m.traceCacheMu.Unlock()
	if elem, ok := m.traceIndex[traceID]; ok {
		elem.Value = traceKeyEntry{traceID: traceID, threadKey: threadKey, expiresAt: now.Add(m.traceTTL)}
		m.traceLRU.MoveToFront(elem)
		return
	}
	elem := m.traceLRU.PushFront(traceKeyEntry{traceID: traceID, threadKey: threadKey, expiresAt: now.Add(m.traceTTL)})
	m.traceIndex[traceID] = elem
	for m.traceLRU.Len() > m.traceMax {
		back := m.traceLRU.Back()
		if back == nil {
			break
		}
		ev := back.Value.(traceKeyEntry)
		delete(m.traceIndex, ev.traceID)
		m.traceLRU.Remove(back)
	}
}

func (m *Mapper) getTraceKey(traceID string, now time.Time) (string, bool) {
	m.traceCacheMu.Lock()
	defer m.traceCacheMu.Unlock()
	elem, ok := m.traceIndex[traceID]
	if !ok {
		return "", false
	}
	entry := elem.Value.(traceKeyEntry)
	if now.After(entry.expiresAt) {
		delete(m.traceIndex, traceID)
		m.traceLRU.Remove(elem)
		return "", false
	}
	m.traceLRU.MoveToFront(elem)
	return entry.threadKey, true
}

func hasAnyAttr(attrs map[string]*commonpb.AnyValue, keys ...string) bool {
	for _, key := range keys {
		if strings.TrimSpace(attrString(attrs, key)) != "" {
			return true
		}
	}
	return false
}

func isMarkedSpan(spanAttrs, resAttrs map[string]*commonpb.AnyValue) bool {
	if hasAnyAttr(spanAttrs,
		"threadify.step_name",
		"threadify.thread_key",
		"threadify.thread_id",
		"threadify.thread_token",
		"threadify.rulebook",
	) {
		return true
	}
	return hasAnyAttr(resAttrs,
		"threadify.thread_key",
		"threadify.thread_id",
		"threadify.thread_token",
	)
}

func resolveExplicitKey(service string, attrs map[string]*commonpb.AnyValue, decision policy.Decision, snap policySnapshot) string {
	if key := strings.TrimSpace(attrString(attrs, "threadify.thread_key")); key != "" {
		return key
	}
	if snap.cfg.UseWorkflowRunID() {
		if runID := strings.TrimSpace(attrString(attrs, "workflow.run_id")); runID != "" {
			return "workflow:" + runID
		}
	}
	if decision.ThreadKeyAttribute != "" {
		if val := strings.TrimSpace(attrString(attrs, decision.ThreadKeyAttribute)); val != "" {
			return policy.FormatThreadKey(decision.ThreadKeyAttribute, val)
		}
	}
	return snap.resolveConfiguredAttrKey(service, attrs)
}

func kvMap(kvs []*commonpb.KeyValue) map[string]*commonpb.AnyValue {
	out := make(map[string]*commonpb.AnyValue, len(kvs))
	for _, kv := range kvs {
		if kv != nil && kv.GetKey() != "" {
			out[kv.GetKey()] = kv.GetValue()
		}
	}
	return out
}

func mergeAttrs(res, span map[string]*commonpb.AnyValue) map[string]*commonpb.AnyValue {
	out := make(map[string]*commonpb.AnyValue, len(res)+len(span))
	for k, v := range res {
		out[k] = v
	}
	for k, v := range span {
		out[k] = v
	}
	return out
}

func extractServiceName(attrs map[string]*commonpb.AnyValue, scopeName string) string {
	for _, key := range []string{"threadify.service", "service.name"} {
		if v := strings.TrimSpace(attrString(attrs, key)); v != "" {
			return v
		}
	}
	if s := strings.TrimSpace(scopeName); s != "" {
		return s
	}
	return "unknown-service"
}

func collectAttrNames(attrs map[string]*commonpb.AnyValue, stripSet map[string]struct{}) []string {
	names := make([]string, 0, len(attrs))
	for k := range attrs {
		if k == "" || strings.HasPrefix(k, "threadify.") || strings.HasPrefix(k, "otel.") {
			continue
		}
		if _, stripped := stripSet[strings.ToLower(k)]; stripped {
			continue
		}
		if len(k) > policy.MaxAttrNameBytes {
			continue
		}
		names = append(names, k)
	}
	return names
}

func extractContext(attrs map[string]*commonpb.AnyValue, stripSet map[string]struct{}) map[string]string {
	out := make(map[string]string)
	for k, v := range attrs {
		if strings.HasPrefix(k, "threadify.") {
			continue
		}
		if _, stripped := stripSet[strings.ToLower(k)]; stripped {
			continue
		}
		if s := anyValueString(v); s != "" {
			out[k] = s
		}
	}
	// Explicit threadify.context.<key> overrides generic span attributes.
	for k, v := range attrs {
		if ctxKey, ok := strings.CutPrefix(k, "threadify.context."); ok && ctxKey != "" {
			if _, stripped := stripSet[strings.ToLower(ctxKey)]; stripped {
				continue
			}
			out[ctxKey] = anyValueString(v)
		}
	}
	return out
}

func extractRefs(attrs map[string]*commonpb.AnyValue, globalRefs map[string]string) map[string]string {
	out := make(map[string]string)
	for attrName, refKey := range globalRefs {
		if val := strings.TrimSpace(attrString(attrs, attrName)); val != "" && refKey != "" {
			out[refKey] = val
		}
	}
	for k, v := range attrs {
		if refKey, ok := strings.CutPrefix(k, "threadify.ref."); ok && refKey != "" {
			if val := strings.TrimSpace(anyValueString(v)); val != "" {
				out[refKey] = val
			}
		}
	}
	return out
}

func extractTags(attrs map[string]*commonpb.AnyValue) []string {
	v, ok := attrs["threadify.tags"]
	if !ok || v == nil {
		return nil
	}
	if arr := v.GetArrayValue(); arr != nil {
		out := make([]string, 0, len(arr.GetValues()))
		for _, elem := range arr.GetValues() {
			if s := strings.TrimSpace(anyValueString(elem)); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	if s := strings.TrimSpace(anyValueString(v)); s != "" {
		return []string{s}
	}
	return nil
}

func extractSubSteps(events []*tracepb.Span_Event, stripSet map[string]struct{}, fallback time.Time) []SubStep {
	if len(events) == 0 {
		return nil
	}
	out := make([]SubStep, 0, len(events))
	for _, ev := range events {
		if ev == nil || strings.TrimSpace(ev.GetName()) == "" {
			continue
		}
		payload := make(map[string]any)
		for _, kv := range ev.GetAttributes() {
			if kv == nil || kv.GetKey() == "" {
				continue
			}
			if _, stripped := stripSet[strings.ToLower(kv.GetKey())]; stripped {
				continue
			}
			payload[kv.GetKey()] = anyValueGo(kv.GetValue())
		}
		status := "success"
		if ev.GetName() == "exception" {
			status = "failed"
		}
		out = append(out, SubStep{
			Name:       ev.GetName(),
			Status:     status,
			Payload:    payload,
			RecordedAt: formatUnixNano(ev.GetTimeUnixNano(), fallback),
		})
	}
	return out
}

func formatUnixNano(ns uint64, fallback time.Time) string {
	if ns == 0 {
		return fallback.UTC().Format(time.RFC3339Nano)
	}
	return time.Unix(0, int64(ns)).UTC().Format(time.RFC3339Nano)
}

func attrString(attrs map[string]*commonpb.AnyValue, key string) string {
	v, ok := attrs[key]
	if !ok || v == nil {
		return ""
	}
	return anyValueString(v)
}

func anyValueString(v *commonpb.AnyValue) string {
	if v == nil || v.Value == nil {
		return ""
	}
	switch val := v.Value.(type) {
	case *commonpb.AnyValue_StringValue:
		return val.StringValue
	case *commonpb.AnyValue_BoolValue:
		return strconv.FormatBool(val.BoolValue)
	case *commonpb.AnyValue_IntValue:
		return strconv.FormatInt(val.IntValue, 10)
	case *commonpb.AnyValue_DoubleValue:
		return strconv.FormatFloat(val.DoubleValue, 'f', -1, 64)
	default:
		b, err := json.Marshal(anyValueGo(v))
		if err != nil {
			return ""
		}
		return string(b)
	}
}

func anyValueGo(v *commonpb.AnyValue) any {
	if v == nil {
		return nil
	}
	switch val := v.Value.(type) {
	case *commonpb.AnyValue_StringValue:
		return val.StringValue
	case *commonpb.AnyValue_BoolValue:
		return val.BoolValue
	case *commonpb.AnyValue_IntValue:
		return val.IntValue
	case *commonpb.AnyValue_DoubleValue:
		return val.DoubleValue
	case *commonpb.AnyValue_ArrayValue:
		return anyArrayGo(val.ArrayValue)
	case *commonpb.AnyValue_KvlistValue:
		return anyKVListGo(val.KvlistValue)
	case *commonpb.AnyValue_BytesValue:
		return hex.EncodeToString(val.BytesValue)
	default:
		return nil
	}
}

func anyArrayGo(arr *commonpb.ArrayValue) []any {
	out := make([]any, 0, len(arr.GetValues()))
	for _, elem := range arr.GetValues() {
		out = append(out, anyValueGo(elem))
	}
	return out
}

func anyKVListGo(kvl *commonpb.KeyValueList) map[string]any {
	out := make(map[string]any, len(kvl.GetValues()))
	for _, kv := range kvl.GetValues() {
		if kv != nil {
			out[kv.GetKey()] = anyValueGo(kv.GetValue())
		}
	}
	return out
}
