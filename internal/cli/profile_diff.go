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

func profileDiffRefSets(before, after []string) (added, removed []string) {
	beforeRefs := toSet(before)
	afterRefs := toSet(after)
	for r := range afterRefs {
		if !beforeRefs[r] {
			added = append(added, r)
		}
	}
	for r := range beforeRefs {
		if !afterRefs[r] {
			removed = append(removed, r)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

func profileDiffMetricMaps(before, after map[string]string) (added, removed, changed []string) {
	for k, afterVal := range after {
		beforeVal, ok := before[k]
		if !ok {
			added = append(added, k)
		} else if beforeVal != afterVal {
			changed = append(changed, k)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			removed = append(removed, k)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	sort.Strings(changed)
	return added, removed, changed
}

func profileOverviewChange(beforeOverview, afterOverview string) string {
	switch {
	case beforeOverview == "" && afterOverview != "":
		return "added"
	case beforeOverview != "" && afterOverview == "":
		return "removed"
	case beforeOverview != afterOverview:
		return "changed"
	default:
		return ""
	}
}

func summarizeProfileDiff(beforeSource, afterSource string) profileDiffSummary {
	before, after := profileMetadata(beforeSource, ""), profileMetadata(afterSource, "")
	refsAdded, refsRemoved := profileDiffRefSets(before.refs, after.refs)
	metricsAdded, metricsRemoved, metricsChanged := profileDiffMetricMaps(before.metrics, after.metrics)
	return profileDiffSummary{
		RefsAdded:      refsAdded,
		RefsRemoved:    refsRemoved,
		MetricsAdded:   metricsAdded,
		MetricsRemoved: metricsRemoved,
		MetricsChanged: metricsChanged,
		OverviewChange: profileOverviewChange(before.overview, after.overview),
	}
}
