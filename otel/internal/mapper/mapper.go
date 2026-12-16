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

type traceKeyEntry struct {
	traceID   string
	threadKey string
	expiresAt time.Time
}

// Mapper evaluates OTLP trace batches against the compiled TOML policy, updates
// in-memory operation tallies, strips configured attributes, and maps kept spans
// into Threadify steps.
type Mapper struct {
	mu               sync.RWMutex
	cfg              config.Config
	compiled         *policy.CompiledTeamPolicy
	stripSet         map[string]struct{}
	serviceStripSets map[string]map[string]struct{}
	serviceRefs      map[string]map[string]string
	tally            *tally.Store
	now              func() time.Time
	traceCacheMu     sync.Mutex
	traceLRU         *list.List
	traceIndex       map[string]*list.Element
	traceMax         int
	traceTTL         time.Duration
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
	strip := make(map[string]struct{}, len(cfg.StripAttributes))
	for _, k := range cfg.StripAttributes {
		if trimmed := strings.ToLower(strings.TrimSpace(k)); trimmed != "" {
			strip[trimmed] = struct{}{}
		}
	}
	var svcStrips map[string]map[string]struct{}
	var svcRefs map[string]map[string]string
	if len(cfg.Services) > 0 {
		for svc, sc := range cfg.Services {
			if len(sc.StripAttributes) > 0 {
				if svcStrips == nil {
					svcStrips = make(map[string]map[string]struct{}, len(cfg.Services))
				}
				mergedStrip := make(map[string]struct{}, len(strip)+len(sc.StripAttributes))
				for k := range strip {
					mergedStrip[k] = struct{}{}
				}
				for _, k := range sc.StripAttributes {
					if trimmed := strings.ToLower(strings.TrimSpace(k)); trimmed != "" {
						mergedStrip[trimmed] = struct{}{}
					}
				}
				svcStrips[svc] = mergedStrip
			}
			if len(sc.Refs) > 0 {
				if svcRefs == nil {
					svcRefs = make(map[string]map[string]string, len(cfg.Services))
				}
				mergedRefs := make(map[string]string, len(cfg.Refs)+len(sc.Refs))
				for k, v := range cfg.Refs {
					mergedRefs[k] = v
				}
				for k, v := range sc.Refs {
					mergedRefs[k] = v
				}
				svcRefs[svc] = mergedRefs
			}
		}
	}
	m.mu.Lock()
	m.cfg = cfg
	m.compiled = compiled
	m.stripSet = strip
	m.serviceStripSets = svcStrips
	m.serviceRefs = svcRefs
	m.mu.Unlock()
}

// SnapshotConfig returns a copy of the active Config for admin inspection.
func (m *Mapper) SnapshotConfig() config.Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

// MapRequest evaluates every span in req, updates tallies, and returns matched steps.
func (m *Mapper) MapRequest(req *coltracepb.ExportTraceServiceRequest) BatchResult {
	if req == nil {
		return BatchResult{}
	}

	m.mu.RLock()
	cfg := m.cfg
	compiled := m.compiled
	stripSet := m.stripSet
	serviceStripSets := m.serviceStripSets
	serviceRefs := m.serviceRefs
	m.mu.RUnlock()

	now := m.now().UTC()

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

	var items []spanItem
	traceExplicitKeys := make(map[string]map[string]struct{})
	tallyMap := make(map[policy.OperationKey]*policy.TallyDelta)
	tallyTraces := make(map[policy.OperationKey]map[string]struct{})

	for _, rs := range req.GetResourceSpans() {
		resAttr := kvMap(rs.GetResource().GetAttributes())
		for _, ss := range rs.GetScopeSpans() {
			scopeName := ss.GetScope().GetName()
			for _, sp := range ss.GetSpans() {
				if sp == nil {
					continue
				}
				spanAttr := kvMap(sp.GetAttributes())
				merged := mergeAttrs(resAttr, spanAttr)

				service := extractServiceName(merged, scopeName)
				effectiveStrip := stripSet
				if s, ok := serviceStripSets[service]; ok {
					effectiveStrip = s
				}
				httpRoute := attrString(merged, "http.route")
				httpMethod := attrString(merged, "http.request.method")
				if httpMethod == "" {
					httpMethod = attrString(merged, "http.method")
				}
				operation := policy.OperationName(sp.GetName(), httpRoute, httpMethod)
				marked := isMarkedSpan(spanAttr)
				defaultStep := strings.TrimSpace(attrString(spanAttr, "threadify.step_name"))
				if defaultStep == "" {
					defaultStep = operation
				}
				attrNames := collectAttrNames(merged, effectiveStrip)

				traceID := hex.EncodeToString(sp.GetTraceId())
				spanID := hex.EncodeToString(sp.GetSpanId())

				opKey := policy.OperationKey{Service: service, Operation: operation}
				delta, ok := tallyMap[opKey]
				if !ok {
					delta = &policy.TallyDelta{
						Service:         service,
						Operation:       operation,
						DefaultStepName: defaultStep,
						AttributeCounts: make(map[string]int64, len(attrNames)),
						LastSeenAt:      now,
					}
					tallyMap[opKey] = delta
					tallyTraces[opKey] = make(map[string]struct{})
				}
				delta.SpanCount++
				if traceID != "" {
					tallyTraces[opKey][traceID] = struct{}{}
				}
				if marked {
					delta.Marked = true
				}
				if defaultStep != "" {
					delta.DefaultStepName = defaultStep
				}
				for _, name := range attrNames {
					delta.AttributeCounts[name]++
				}

				decision := compiled.Evaluate(service, operation, marked)
				explicitKey := resolveExplicitKey(merged, decision, cfg.UseWorkflowRunID())
				if traceID != "" && explicitKey != "" {
					if traceExplicitKeys[traceID] == nil {
						traceExplicitKeys[traceID] = make(map[string]struct{})
					}
					traceExplicitKeys[traceID][explicitKey] = struct{}{}
				}

				items = append(items, spanItem{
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
				})
			}
		}
	}

	if m.tally != nil && len(tallyMap) > 0 {
		deltas := make([]policy.TallyDelta, 0, len(tallyMap))
		for k, d := range tallyMap {
			d.TraceCount = int64(len(tallyTraces[k]))
			deltas = append(deltas, *d)
		}
		m.tally.Record(deltas)
	}

	// Single-key traces bind traceID -> key in the local LRU so sibling spans follow it.
	singleTraceKey := make(map[string]string, len(traceExplicitKeys))
	for traceID, keys := range traceExplicitKeys {
		if len(keys) == 1 {
			for k := range keys {
				singleTraceKey[traceID] = k
				m.putTraceKey(traceID, k, now)
			}
		}
	}

	res := BatchResult{TotalSpans: len(items)}
	for _, it := range items {
		if !it.decision.Capture {
			res.DroppedSpans++
			continue
		}

		stepName := it.defaultStep
		if it.decision.StepName != "" {
			stepName = it.decision.StepName
		}

		threadToken := strings.TrimSpace(attrString(it.mergedAttr, "threadify.thread_token"))
		threadID := strings.TrimSpace(attrString(it.mergedAttr, "threadify.thread_id"))
		threadKey := it.explicitKey
		if threadToken == "" && threadID == "" && threadKey == "" && it.traceID != "" {
			if k, ok := singleTraceKey[it.traceID]; ok {
				threadKey = k
			} else if k, ok := m.getTraceKey(it.traceID, now); ok {
				threadKey = k
			} else {
				threadKey = "trace:" + it.traceID
			}
		}

		rulebook := strings.TrimSpace(attrString(it.mergedAttr, "threadify.rulebook"))
		if rulebook == "" {
			rulebook = it.decision.Rulebook
		}
		label := strings.TrimSpace(attrString(it.mergedAttr, "threadify.label"))
		if label == "" {
			label = it.operation
		}
		role := strings.TrimSpace(attrString(it.mergedAttr, "threadify.role"))
		if role == "" {
			role = "owner"
		}
		invocationID := strings.TrimSpace(attrString(it.mergedAttr, "threadify.invocation_id"))
		tags := extractTags(it.mergedAttr)
		effectiveRefs := cfg.Refs
		if r, ok := serviceRefs[it.service]; ok {
			effectiveRefs = r
		}
		refs := extractRefs(it.mergedAttr, effectiveRefs)
		if it.traceID != "" {
			if _, exists := refs["otel_trace_id"]; !exists {
				refs["otel_trace_id"] = it.traceID
			}
		}
		ctxMap := extractContext(it.mergedAttr, it.stripSet)
		subSteps := extractSubSteps(it.span.GetEvents(), it.stripSet, now)

		status := "success"
		if it.span.GetStatus().GetCode() == tracepb.Status_STATUS_CODE_ERROR {
			status = "failed"
			if msg := strings.TrimSpace(it.span.GetStatus().GetMessage()); msg != "" {
				ctxMap["error"] = msg
			}
		}

		startedAt := formatUnixNano(it.span.GetStartTimeUnixNano(), now)
		finishedAt := formatUnixNano(it.span.GetEndTimeUnixNano(), now)
		idempKey := ""
		if it.traceID != "" && it.spanID != "" {
			idempKey = fmt.Sprintf("otel:%s:%s", it.traceID, it.spanID)
		}

		runComplete := strings.EqualFold(strings.TrimSpace(attrString(it.spanAttr, "threadify.run.complete")), "true")
		isRoot := len(it.span.GetParentSpanId()) == 0
		singleTraceDefault := threadToken == "" && threadID == "" && strings.HasPrefix(threadKey, "trace:")
		completeThread := runComplete || (isRoot && singleTraceDefault && rulebook == "")

		res.Steps = append(res.Steps, MappedStep{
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
			StartedAt:      startedAt,
			FinishedAt:     finishedAt,
			Context:        ctxMap,
			SubSteps:       subSteps,
			CompleteThread: completeThread,
		})
	}
	return res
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

func isMarkedSpan(spanAttrs map[string]*commonpb.AnyValue) bool {
	for _, key := range []string{
		"threadify.step_name",
		"threadify.thread_key",
		"threadify.thread_id",
		"threadify.thread_token",
		"threadify.rulebook",
	} {
		if strings.TrimSpace(attrString(spanAttrs, key)) != "" {
			return true
		}
	}
	return false
}

func resolveExplicitKey(attrs map[string]*commonpb.AnyValue, decision policy.Decision, useWorkflowRunID bool) string {
	if key := strings.TrimSpace(attrString(attrs, "threadify.thread_key")); key != "" {
		return key
	}
	if useWorkflowRunID {
		if runID := strings.TrimSpace(attrString(attrs, "workflow.run_id")); runID != "" {
			return "workflow:" + runID
		}
	}
	if decision.ThreadKeyAttribute != "" {
		if val := strings.TrimSpace(attrString(attrs, decision.ThreadKeyAttribute)); val != "" {
			return policy.FormatThreadKey(decision.ThreadKeyAttribute, val)
		}
	}
	return ""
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
	if v == nil || v.Value == nil {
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
		out := make([]any, 0, len(val.ArrayValue.GetValues()))
		for _, elem := range val.ArrayValue.GetValues() {
			out = append(out, anyValueGo(elem))
		}
		return out
	case *commonpb.AnyValue_KvlistValue:
		out := make(map[string]any, len(val.KvlistValue.GetValues()))
		for _, kv := range val.KvlistValue.GetValues() {
			if kv != nil {
				out[kv.GetKey()] = anyValueGo(kv.GetValue())
			}
		}
		return out
	case *commonpb.AnyValue_BytesValue:
		return hex.EncodeToString(val.BytesValue)
	default:
		return nil
	}
}
