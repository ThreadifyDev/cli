package cli

import (
	"sort"
)

type profileDiffSummary struct {
	RefsAdded      []string `json:"refsAdded,omitempty"`
	RefsRemoved    []string `json:"refsRemoved,omitempty"`
	MetricsAdded   []string `json:"metricsAdded,omitempty"`
	MetricsRemoved []string `json:"metricsRemoved,omitempty"`
	MetricsChanged []string `json:"metricsChanged,omitempty"`
	OverviewChange string   `json:"overviewChange,omitempty"`
}

func summarizeProfileDiff(beforeSource, afterSource string) profileDiffSummary {
	var s profileDiffSummary

	beforeRefs := toSet(extractProfileRefs(beforeSource))
	afterRefs := toSet(extractProfileRefs(afterSource))
	for r := range afterRefs {
		if !beforeRefs[r] {
			s.RefsAdded = append(s.RefsAdded, r)
		}
	}
	for r := range beforeRefs {
		if !afterRefs[r] {
			s.RefsRemoved = append(s.RefsRemoved, r)
		}
	}
	sort.Strings(s.RefsAdded)
	sort.Strings(s.RefsRemoved)

	_, beforeMetrics := extractProfileMetricsMap(beforeSource)
	_, afterMetrics := extractProfileMetricsMap(afterSource)
	for k, afterVal := range afterMetrics {
		beforeVal, ok := beforeMetrics[k]
		if !ok {
			s.MetricsAdded = append(s.MetricsAdded, k)
		} else if beforeVal != afterVal {
			s.MetricsChanged = append(s.MetricsChanged, k)
		}
	}
	for k := range beforeMetrics {
		if _, ok := afterMetrics[k]; !ok {
			s.MetricsRemoved = append(s.MetricsRemoved, k)
		}
	}
	sort.Strings(s.MetricsAdded)
	sort.Strings(s.MetricsRemoved)
	sort.Strings(s.MetricsChanged)

	beforeOverview := extractProfileOverviewSection(beforeSource)
	afterOverview := extractProfileOverviewSection(afterSource)
	switch {
	case beforeOverview == "" && afterOverview != "":
		s.OverviewChange = "added"
	case beforeOverview != "" && afterOverview == "":
		s.OverviewChange = "removed"
	case beforeOverview != afterOverview:
		s.OverviewChange = "changed"
	}

	return s
}
