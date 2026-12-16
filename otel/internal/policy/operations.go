package policy

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxOperationsPerTeam      = 500
	MaxRowsPerTeam            = 500
	MaxAttributesPerOperation = 64
	MaxServiceBytes           = 128
	MaxOperationBytes         = 256
	MaxStepNameBytes          = 256
	MaxAttrNameBytes          = 128
	MaxThreadKeyBytes         = 1024
	DefaultWindowHours        = 24
)

var (
	uuidRE        = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	digitsOnlyRE  = regexp.MustCompile(`^[0-9]+$`)
	hexIDRE       = regexp.MustCompile(`(?i)^[0-9a-f]{8,}$`)
	prefixedIDRE  = regexp.MustCompile(`^[a-zA-Z]{2,8}_[a-zA-Z0-9]{6,}$`)
	alphaNumToken = regexp.MustCompile(`^[a-zA-Z0-9_-]{16,}$`)
)

// OperationRule is one saved configuration row for (service, operation).
type OperationRule struct {
	Service            string `json:"service" toml:"service"`
	Operation          string `json:"operation" toml:"operation"`
	Ticked             bool   `json:"ticked" toml:"ticked"`
	StepName           string `json:"step_name,omitempty" toml:"step_name"`
	ThreadKeyAttribute string `json:"thread_key_attribute,omitempty" toml:"thread_key_attribute"`
	Rulebook           string `json:"rulebook,omitempty" toml:"rulebook"`
}

// AdvancedPatterns holds optional pattern/regex rules behind "Advanced".
type AdvancedPatterns struct {
	Include []string `json:"include" toml:"include"`
	Exclude []string `json:"exclude" toml:"exclude"`
}

// TeamConfig is the persisted per-team OTel operation configuration.
type TeamConfig struct {
	TeamID          string                      `json:"team_id"`
	Revision        string                      `json:"revision"`
	Rows            []OperationRule             `json:"rows"`
	Advanced        AdvancedPatterns            `json:"advanced"`
	ServiceAdvanced map[string]AdvancedPatterns `json:"service_advanced,omitempty"`
	UpdatedAt       *time.Time                  `json:"updated_at,omitempty"`
}

// AttributeStat records how often an attribute name appeared on an operation.
// Values are never stored.
type AttributeStat struct {
	Name    string  `json:"name"`
	Count   int64   `json:"count"`
	Percent float64 `json:"percent"`
}

// RulebookRef links an operation's step to a rulebook that references it.
type RulebookRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// UnproducedRulebookStep warns that a rulebook references a step no ticked row
// (or marked span) currently produces.
type UnproducedRulebookStep struct {
	StepName  string        `json:"step_name"`
	Rulebooks []RulebookRef `json:"rulebooks"`
}

// ObservedOperation is the aggregated rolling-window tally for one (service, operation).
type ObservedOperation struct {
	Service         string
	Operation       string
	SpanCount       int64
	TraceCount      int64
	Marked          bool
	DefaultStepName string
	AttributeCounts map[string]int64
	FirstSeenAt     *time.Time
	LastSeenAt      *time.Time
}

// TallyDelta is emitted by OTLP ingestion batches for observed spans (unticked and ticked).
// It contains only attribute names and counts—never attribute values.
type TallyDelta struct {
	Service         string
	Operation       string
	SpanCount       int64
	TraceCount      int64
	Marked          bool
	DefaultStepName string
	AttributeCounts map[string]int64
	LastSeenAt      time.Time
}

// OperationView is one row in the Connectors -> OpenTelemetry list.
type OperationView struct {
	Service            string          `json:"service"`
	Operation          string          `json:"operation"`
	Ticked             bool            `json:"ticked"`
	Explicit           bool            `json:"explicit"`
	Marked             bool            `json:"marked"`
	DefaultStepName    string          `json:"default_step_name"`
	StepName           string          `json:"step_name,omitempty"`
	ThreadKeyAttribute string          `json:"thread_key_attribute,omitempty"`
	SpanCount          int64           `json:"span_count"`
	TraceCount         int64           `json:"trace_count"`
	LastSeenAt         *time.Time      `json:"last_seen_at,omitempty"`
	FirstSeenAt        *time.Time      `json:"first_seen_at,omitempty"`
	Attributes         []AttributeStat `json:"attributes"`
	UsedByRulebooks    []RulebookRef   `json:"used_by_rulebooks"`
	MatchedByAdvanced  string          `json:"matched_by_advanced,omitempty"`
}

// TeamOperationsResponse is returned by GraphQL otelOperations and REST save.
type TeamOperationsResponse struct {
	TeamID                  string                   `json:"team_id"`
	TeamName                string                   `json:"team_name,omitempty"`
	TeamSlug                string                   `json:"team_slug,omitempty"`
	Revision                string                   `json:"revision"`
	UpdatedAt               *time.Time               `json:"updated_at,omitempty"`
	CanManage               bool                     `json:"can_manage"`
	WindowHours             int                      `json:"window_hours"`
	Operations              []OperationView          `json:"operations"`
	Advanced                AdvancedPatterns         `json:"advanced"`
	UnproducedRulebookSteps []UnproducedRulebookStep `json:"unproduced_rulebook_steps"`
	// EstimatedThreadsPerDay is an upper bound: traces captured per day across ticked
	// operations. Fewer threads are created when a thread key groups traces, or when
	// one trace hits several ticked operations (tallies can't tell those apart).
	EstimatedThreadsPerDay int64 `json:"estimated_threads_per_day"`
	EstimatedSpansPerDay   int64 `json:"estimated_spans_per_day"`
}

// PreviewEstimateResponse is returned by POST /v1/engine/otel-operations/preview.
type PreviewEstimateResponse struct {
	// EstimatedThreadsPerDay is an upper bound; see TeamOperationsResponse.
	EstimatedThreadsPerDay  int64                    `json:"estimated_threads_per_day"`
	EstimatedSpansPerDay    int64                    `json:"estimated_spans_per_day"`
	TickedOperations        int                      `json:"ticked_operations"`
	TotalOperations         int                      `json:"total_operations"`
	UnproducedRulebookSteps []UnproducedRulebookStep `json:"unproduced_rulebook_steps"`
	SampleResults           []PreviewSpan            `json:"sample_results,omitempty"`
}

// Decision is the ingestion-time evaluation result for a single span.
type Decision struct {
	Capture            bool
	ExplicitRow        bool
	StepName           string
	ThreadKeyAttribute string
	Rulebook           string
	MatchedAdvanced    string
}

// Store persists per-team OTel operation configs and rolling-window tallies.
type Store interface {
	LoadConfig(ctx context.Context, companyID, teamID string) (TeamConfig, error)
	LoadPolicy(ctx context.Context, companyID, teamID string) (*CompiledTeamPolicy, error)
	SaveConfig(ctx context.Context, companyID, teamID, revision string, rows []OperationRule, advanced AdvancedPatterns) (TeamConfig, error)
	RecordTallies(ctx context.Context, companyID, teamID string, deltas []TallyDelta) error
	LoadTallies(ctx context.Context, companyID, teamID string, windowHours int) ([]ObservedOperation, error)
}

// OperationKey uniquely identifies a row within a team.
type OperationKey struct {
	Service   string
	Operation string
}

type compiledAdvanced struct {
	include []pattern
	exclude []pattern
}

// CompiledTeamPolicy is a compiled, read-only matcher for one team's OTel operations.
type CompiledTeamPolicy struct {
	rows            map[OperationKey]OperationRule
	globalAdvanced  compiledAdvanced
	serviceAdvanced map[string]compiledAdvanced
}

// CompileTeamPolicy validates and compiles a team's saved operation rows and advanced patterns.
func CompileTeamPolicy(cfg TeamConfig) (*CompiledTeamPolicy, error) {
	rows, err := NormalizeRows(cfg.Rows)
	if err != nil {
		return nil, err
	}
	adv, err := NormalizeAdvanced(cfg.Advanced)
	if err != nil {
		return nil, err
	}
	globalInc, err := compilePatterns(adv.Include)
	if err != nil {
		return nil, fmt.Errorf("advanced include: %w", err)
	}
	globalExc, err := compilePatterns(adv.Exclude)
	if err != nil {
		return nil, fmt.Errorf("advanced exclude: %w", err)
	}

	var svcAdvMap map[string]compiledAdvanced
	if len(cfg.ServiceAdvanced) > 0 {
		svcAdvMap = make(map[string]compiledAdvanced, len(cfg.ServiceAdvanced))
		for rawSvc, rawAdv := range cfg.ServiceAdvanced {
			svc := strings.TrimSpace(rawSvc)
			if err := validateField("service", svc, MaxServiceBytes, true); err != nil {
				return nil, fmt.Errorf("service advanced: %w", err)
			}
			normSvcAdv, err := NormalizeAdvanced(rawAdv)
			if err != nil {
				return nil, fmt.Errorf("service %q %w", svc, err)
			}
			inc, err := compilePatterns(normSvcAdv.Include)
			if err != nil {
				return nil, fmt.Errorf("service %q advanced include: %w", svc, err)
			}
			exc, err := compilePatterns(normSvcAdv.Exclude)
			if err != nil {
				return nil, fmt.Errorf("service %q advanced exclude: %w", svc, err)
			}
			if len(inc) > 0 || len(exc) > 0 {
				svcAdvMap[svc] = compiledAdvanced{include: inc, exclude: exc}
			}
		}
	}

	rowMap := make(map[OperationKey]OperationRule, len(rows))
	for _, r := range rows {
		rowMap[OperationKey{Service: r.Service, Operation: r.Operation}] = r
	}
	return &CompiledTeamPolicy{
		rows:            rowMap,
		globalAdvanced:  compiledAdvanced{include: globalInc, exclude: globalExc},
		serviceAdvanced: svcAdvMap,
	}, nil
}

// Evaluate decides whether a span with (service, operation, marked) is captured.
// Precedence:
//  1. Explicit row for (service, operation) always wins (allowing marked spans to be unticked).
//  2. Marked spans (threadify.* set in code) are ticked by default.
//  3. Advanced pattern rules (service-scoped and global include + exclude; exclude wins) match unmarked spans without an explicit row.
//  4. Otherwise dropped (new teams start with nothing ticked).
func (p *CompiledTeamPolicy) Evaluate(service, operation string, marked bool) Decision {
	if p != nil {
		if row, ok := p.rows[OperationKey{Service: service, Operation: operation}]; ok {
			return Decision{
				Capture:            row.Ticked,
				ExplicitRow:        true,
				StepName:           row.StepName,
				ThreadKeyAttribute: row.ThreadKeyAttribute,
				Rulebook:           row.Rulebook,
			}
		}
	}
	if marked {
		return Decision{Capture: true}
	}
	if p != nil {
		var svcAdv compiledAdvanced
		if len(p.serviceAdvanced) > 0 {
			svcAdv = p.serviceAdvanced[service]
		}
		matched := match(svcAdv.include, operation)
		if matched == "" {
			matched = match(p.globalAdvanced.include, operation)
		}
		if matched != "" {
			if match(svcAdv.exclude, operation) != "" || match(p.globalAdvanced.exclude, operation) != "" {
				return Decision{Capture: false}
			}
			return Decision{
				Capture:         true,
				MatchedAdvanced: matched,
			}
		}
	}
	return Decision{Capture: false}
}

// OperationName computes a bounded, ID-normalised operation name from a span's
// name and optional http.route / http.request.method attributes.
func OperationName(spanName, httpRoute, httpMethod string) string {
	route := strings.TrimSpace(httpRoute)
	method := strings.ToUpper(strings.TrimSpace(httpMethod))
	var raw string
	if route != "" {
		normRoute := normalizePathLike(route)
		if method != "" && !strings.HasPrefix(strings.ToUpper(normRoute), method+" ") {
			raw = method + " " + normRoute
		} else {
			raw = normRoute
		}
	} else {
		raw = normalizeSpanName(strings.TrimSpace(spanName))
	}
	if raw == "" {
		raw = "unknown"
	}
	return truncateUTF8(raw, MaxOperationBytes)
}

func normalizeSpanName(name string) string {
	if name == "" {
		return ""
	}
	// Handle "METHOD /path/to/123?foo=bar" or "/path/to/123"
	if idx := strings.IndexByte(name, '/'); idx >= 0 {
		// Split at whitespace before the path if present (e.g. "GET /orders/123")
		prefix := ""
		pathPart := name
		if idx > 0 {
			if sp := strings.LastIndexByte(name[:idx], ' '); sp >= 0 {
				prefix = strings.TrimSpace(name[:sp])
				pathPart = strings.TrimSpace(name[sp+1:])
			}
		}
		normPath := normalizePathLike(pathPart)
		if prefix != "" {
			return prefix + " " + normPath
		}
		return normPath
	}
	// Replace standalone UUIDs in non-path span names.
	return uuidRE.ReplaceAllString(name, ":id")
}

func normalizePathLike(s string) string {
	// Drop query string and fragment if present.
	if q := strings.IndexAny(s, "?#"); q >= 0 {
		s = s[:q]
	}
	// Replace UUIDs first.
	s = uuidRE.ReplaceAllString(s, ":id")
	if !strings.Contains(s, "/") {
		return s
	}
	parts := strings.Split(s, "/")
	for i, seg := range parts {
		if seg == "" || strings.HasPrefix(seg, ":") || (strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}")) {
			continue
		}
		if isDynamicPathSegment(seg) {
			parts[i] = ":id"
		}
	}
	return strings.Join(parts, "/")
}

func isDynamicPathSegment(seg string) bool {
	if digitsOnlyRE.MatchString(seg) {
		return true
	}
	if hexIDRE.MatchString(seg) {
		// Require at least one digit or length >= 16 so normal words like "deadbeef" don't false-positive unless long.
		if len(seg) >= 16 || strings.ContainsAny(seg, "0123456789") {
			return true
		}
	}
	if prefixedIDRE.MatchString(seg) && strings.ContainsAny(seg, "0123456789") {
		return true
	}
	if alphaNumToken.MatchString(seg) && strings.ContainsAny(seg, "0123456789") && hasAlpha(seg) {
		return true
	}
	return false
}

func hasAlpha(s string) bool {
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := 0
	for i := range s {
		if i > maxBytes {
			break
		}
		n = i
	}
	return s[:n]
}

// FormatThreadKey derives the thread key for a row's key attribute.
// For example: ("order.id", "12345") -> "order:12345".
func FormatThreadKey(attrName, attrValue string) string {
	name := strings.TrimSpace(attrName)
	val := strings.TrimSpace(attrValue)
	if name == "" || val == "" {
		return ""
	}
	prefix := name
	if strings.HasSuffix(prefix, ".id") && len(prefix) > 3 {
		prefix = strings.TrimSuffix(prefix, ".id")
	} else if strings.HasSuffix(prefix, "_id") && len(prefix) > 3 {
		prefix = strings.TrimSuffix(prefix, "_id")
	}
	key := prefix + ":" + val
	if len(key) > MaxThreadKeyBytes || !utf8.ValidString(key) {
		return ""
	}
	return key
}

// NormalizeRows validates and cleans a team's saved operation rows.
func NormalizeRows(rows []OperationRule) ([]OperationRule, error) {
	if len(rows) > MaxRowsPerTeam {
		return nil, fmt.Errorf("at most %d operation rows are allowed per team", MaxRowsPerTeam)
	}
	out := make([]OperationRule, 0, len(rows))
	seen := make(map[OperationKey]struct{}, len(rows))
	for i, raw := range rows {
		svc := strings.TrimSpace(raw.Service)
		op := strings.TrimSpace(raw.Operation)
		step := strings.TrimSpace(raw.StepName)
		keyAttr := strings.TrimSpace(raw.ThreadKeyAttribute)
		rulebook := strings.TrimSpace(raw.Rulebook)

		if err := validateField("service", svc, MaxServiceBytes, true); err != nil {
			return nil, fmt.Errorf("row %d: %w", i+1, err)
		}
		if err := validateField("operation", op, MaxOperationBytes, true); err != nil {
			return nil, fmt.Errorf("row %d: %w", i+1, err)
		}
		if err := validateField("step_name", step, MaxStepNameBytes, false); err != nil {
			return nil, fmt.Errorf("row %d: %w", i+1, err)
		}
		if err := validateField("thread_key_attribute", keyAttr, MaxAttrNameBytes, false); err != nil {
			return nil, fmt.Errorf("row %d: %w", i+1, err)
		}
		if err := validateField("rulebook", rulebook, MaxStepNameBytes, false); err != nil {
			return nil, fmt.Errorf("row %d: %w", i+1, err)
		}
		k := OperationKey{Service: svc, Operation: op}
		if _, dup := seen[k]; dup {
			return nil, fmt.Errorf("row %d: duplicate operation (%s, %s)", i+1, svc, op)
		}
		seen[k] = struct{}{}
		out = append(out, OperationRule{
			Service:            svc,
			Operation:          op,
			Ticked:             raw.Ticked,
			StepName:           step,
			ThreadKeyAttribute: keyAttr,
			Rulebook:           rulebook,
		})
	}
	return out, nil
}

// NormalizeAdvanced validates advanced include/exclude pattern lists.
func NormalizeAdvanced(adv AdvancedPatterns) (AdvancedPatterns, error) {
	inc, err := Normalize(adv.Include)
	if err != nil {
		return AdvancedPatterns{}, fmt.Errorf("advanced include: %w", err)
	}
	exc, err := Normalize(adv.Exclude)
	if err != nil {
		return AdvancedPatterns{}, fmt.Errorf("advanced exclude: %w", err)
	}
	return AdvancedPatterns{Include: inc, Exclude: exc}, nil
}

func validateField(name, val string, maxBytes int, required bool) error {
	if val == "" {
		if required {
			return fmt.Errorf("%s is required", name)
		}
		return nil
	}
	if !utf8.ValidString(val) || len(val) > maxBytes || strings.IndexFunc(val, unicode.IsControl) >= 0 {
		return fmt.Errorf("%s must be valid UTF-8 and at most %d bytes without control characters", name, maxBytes)
	}
	return nil
}

// BuildTeamOperationsView merges saved team config, observed rolling-window tallies,
// and rulebook step references into the dashboard response model.
func BuildTeamOperationsView(
	cfg TeamConfig,
	tallies []ObservedOperation,
	rulebookSteps map[string][]RulebookRef,
	windowHours int,
	now time.Time,
) TeamOperationsResponse {
	if windowHours <= 0 {
		windowHours = DefaultWindowHours
	}
	policy, _ := CompileTeamPolicy(cfg)

	savedMap := make(map[OperationKey]OperationRule, len(cfg.Rows))
	for _, r := range cfg.Rows {
		savedMap[OperationKey{Service: r.Service, Operation: r.Operation}] = r
	}
	tallyMap := make(map[OperationKey]ObservedOperation, len(tallies))
	for _, t := range tallies {
		tallyMap[OperationKey{Service: t.Service, Operation: t.Operation}] = t
	}

	keys := make(map[OperationKey]struct{}, len(savedMap)+len(tallyMap))
	for k := range savedMap {
		keys[k] = struct{}{}
	}
	for k := range tallyMap {
		keys[k] = struct{}{}
	}

	views := make([]OperationView, 0, len(keys))
	producedSteps := make(map[string]struct{})
	var earliestSeen *time.Time

	for k := range keys {
		saved, hasSaved := savedMap[k]
		obs, hasObs := tallyMap[k]

		marked := hasObs && obs.Marked
		decision := Decision{}
		if policy != nil {
			decision = policy.Evaluate(k.Service, k.Operation, marked)
		} else if marked {
			decision.Capture = true
		}

		defaultStep := k.Operation
		if hasObs && obs.DefaultStepName != "" {
			defaultStep = obs.DefaultStepName
		}

		stepName := ""
		keyAttr := ""
		if hasSaved {
			stepName = saved.StepName
			keyAttr = saved.ThreadKeyAttribute
		}

		effectiveStep := defaultStep
		if stepName != "" {
			effectiveStep = stepName
		}

		if decision.Capture && effectiveStep != "" {
			producedSteps[effectiveStep] = struct{}{}
		}

		var attrs []AttributeStat
		if hasObs && len(obs.AttributeCounts) > 0 && obs.SpanCount > 0 {
			attrs = make([]AttributeStat, 0, len(obs.AttributeCounts))
			for attrName, cnt := range obs.AttributeCounts {
				pct := math.Round((float64(cnt)/float64(obs.SpanCount))*1000) / 10
				if pct > 100 {
					pct = 100
				}
				attrs = append(attrs, AttributeStat{
					Name:    attrName,
					Count:   cnt,
					Percent: pct,
				})
			}
			sort.Slice(attrs, func(i, j int) bool {
				if attrs[i].Count != attrs[j].Count {
					return attrs[i].Count > attrs[j].Count
				}
				return attrs[i].Name < attrs[j].Name
			})
		} else {
			attrs = []AttributeStat{}
		}

		usedBy := rulebookSteps[effectiveStep]
		if usedBy == nil {
			usedBy = []RulebookRef{}
		}

		if hasObs && obs.FirstSeenAt != nil {
			if earliestSeen == nil || obs.FirstSeenAt.Before(*earliestSeen) {
				t := *obs.FirstSeenAt
				earliestSeen = &t
			}
		}

		views = append(views, OperationView{
			Service:            k.Service,
			Operation:          k.Operation,
			Ticked:             decision.Capture,
			Explicit:           hasSaved,
			Marked:             marked,
			DefaultStepName:    defaultStep,
			StepName:           stepName,
			ThreadKeyAttribute: keyAttr,
			SpanCount:          obs.SpanCount,
			TraceCount:         obs.TraceCount,
			LastSeenAt:         obs.LastSeenAt,
			FirstSeenAt:        obs.FirstSeenAt,
			Attributes:         attrs,
			UsedByRulebooks:    usedBy,
			MatchedByAdvanced:  decision.MatchedAdvanced,
		})
	}

	sort.Slice(views, func(i, j int) bool {
		if views[i].SpanCount != views[j].SpanCount {
			return views[i].SpanCount > views[j].SpanCount
		}
		if views[i].Service != views[j].Service {
			return views[i].Service < views[j].Service
		}
		return views[i].Operation < views[j].Operation
	})

	unproduced := computeUnproducedRulebookSteps(rulebookSteps, producedSteps)
	estThreads, estSpans := estimateDailyVolume(views, earliestSeen, windowHours, now)

	adv := cfg.Advanced
	if adv.Include == nil {
		adv.Include = []string{}
	}
	if adv.Exclude == nil {
		adv.Exclude = []string{}
	}

	return TeamOperationsResponse{
		TeamID:                  cfg.TeamID,
		Revision:                cfg.Revision,
		UpdatedAt:               cfg.UpdatedAt,
		WindowHours:             windowHours,
		Operations:              views,
		Advanced:                adv,
		UnproducedRulebookSteps: unproduced,
		EstimatedThreadsPerDay:  estThreads,
		EstimatedSpansPerDay:    estSpans,
	}
}

func computeUnproducedRulebookSteps(rulebookSteps map[string][]RulebookRef, produced map[string]struct{}) []UnproducedRulebookStep {
	if len(rulebookSteps) == 0 {
		return []UnproducedRulebookStep{}
	}
	out := make([]UnproducedRulebookStep, 0)
	for stepName, refs := range rulebookSteps {
		if _, ok := produced[stepName]; ok {
			continue
		}
		out = append(out, UnproducedRulebookStep{
			StepName:  stepName,
			Rulebooks: refs,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].StepName < out[j].StepName
	})
	return out
}

// estimateDailyVolume returns an upper bound for threads per day (traces seen per
// ticked operation, summed) and the expected captured spans per day. Tallies are
// per operation, so a trace that hits several ticked operations is counted once
// per operation, and thread-key grouping across traces isn't reflected.
func estimateDailyVolume(views []OperationView, earliestSeen *time.Time, windowHours int, now time.Time) (int64, int64) {
	var tickedTraces, tickedSpans int64
	for _, v := range views {
		if !v.Ticked {
			continue
		}
		tickedSpans += v.SpanCount
		if v.TraceCount > 0 {
			tickedTraces += v.TraceCount
		} else {
			tickedTraces += v.SpanCount
		}
	}
	if tickedSpans == 0 && tickedTraces == 0 {
		return 0, 0
	}
	// Extrapolate observed volume to a 24h day, clamping observation duration to [1h, windowHours]
	// so brand-new traffic doesn't explode estimates while steady traffic maps 1:1 over 24h.
	observedHours := float64(windowHours)
	if earliestSeen != nil && !now.IsZero() && now.After(*earliestSeen) {
		elapsed := now.Sub(*earliestSeen).Hours()
		if elapsed < 1.0 {
			elapsed = 1.0
		}
		if elapsed < observedHours {
			observedHours = elapsed
		}
	}
	scale := 24.0 / observedHours
	return int64(math.Round(float64(tickedTraces) * scale)), int64(math.Round(float64(tickedSpans) * scale))
}

// ErrInvalidConfig is returned when submitted operation rules or advanced patterns are malformed.
var ErrInvalidConfig = errors.New("invalid otel operation configuration")
