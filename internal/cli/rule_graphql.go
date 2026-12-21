package cli

import (
	"context"
	"encoding/json"
	"strings"
)

// Rulebook reads go through GraphQL, the same queries the dashboard and the
// agent use; writes (sync, status changes, deletes) stay on the REST API.

const rulebookProcessSummaryFields = `summary sourceLabel translations { requirement implementation rules } assumptions exceptions { scope reason approvedBy approvedAt } updatedAt updatedBy`

const rulebookVersionFields = `id version name status origin gitCommit source sourceFormat compiled contentHash createdBy imports { name version } processSummary { ` + rulebookProcessSummaryFields + ` }`

const rulebookImporterFields = `name version status pinnedVersion team { id name slug isDefault deleted }`

const rulebookQuery = `query Rulebook($name: String, $version: Int, $status: String) {
  rulebook(name: $name, version: $version, status: $status) {
    rulebook { id name latestVersion liveVersion processSummary { ` + rulebookProcessSummaryFields + ` } }
    version { ` + rulebookVersionFields + ` }
    reach { followingLatest { ` + rulebookImporterFields + ` } pinned { ` + rulebookImporterFields + ` } hiddenImporters }
  }
}`

const rulebookNamesQuery = `query Rulebooks($limit: Int, $offset: Int) {
  rulebooks(limit: $limit, offset: $offset) { totalCount items { name } }
}`

const rulebookReachQuery = `query RulebookReach($name: String!) {
  rulebookReach(name: $name) {
    followingLatest { ` + rulebookImporterFields + ` }
    pinned { ` + rulebookImporterFields + ` }
    hiddenImporters
  }
}`

const rulebookSharingImpactQuery = `query RulebookSharingImpact($name: String!, $sharing: String!, $teams: [String!]) {
  rulebookSharingImpact(name: $name, sharing: $sharing, teams: $teams) {
    ` + rulebookImporterFields + `
  }
}`

const rulebookTestQuery = `query RulebookTest($input: RulebookTestInput!) {
  rulebookTest(input: $input) {
    rulebook resolvedRulebook baselineVersion overridesUsed
    threadsMatched threadsEvaluated truncated wouldPass wouldFail
    baselineViolations candidateViolations newViolations resolvedViolations unchangedViolations
    candidate { matched evaluated incomplete errored truncated unsupportedTriggers missingEvidence }
    baseline { matched evaluated incomplete errored truncated unsupportedTriggers missingEvidence }
    deprecatedImports { name version deprecation { message date deprecatedAt deprecatedBy } }
    warnings
    examples {
      threadId status refs tags wouldPass
      added { step rule sourceRulebook sourceVersion severity outcome message }
      resolved { step rule sourceRulebook sourceVersion severity outcome message }
      unchanged { step rule sourceRulebook sourceVersion severity outcome message }
    }
  }
}`

const rulesSdkQuery = `query RulesSdk { rulesSdk { etag types } }`

// graphRulebookVersion is a version as GraphQL returns it.
type graphRulebookVersion struct {
	ID             string                     `json:"id"`
	Version        int                        `json:"version"`
	Name           string                     `json:"name"`
	Status         string                     `json:"status"`
	Origin         *string                    `json:"origin"`
	GitCommit      *string                    `json:"gitCommit"`
	Source         string                     `json:"source"`
	SourceFormat   string                     `json:"sourceFormat"`
	Compiled       string                     `json:"compiled"`
	ContentHash    string                     `json:"contentHash"`
	CreatedBy      *string                    `json:"createdBy"`
	Imports        []rulebookImportSpec       `json:"imports"`
	ProcessSummary *rulebookProcessSummaryDTO `json:"processSummary,omitempty"`
}

func (v graphRulebookVersion) dto() rulebookVersionDTO {
	out := rulebookVersionDTO{
		ID: v.ID, Version: v.Version, Source: v.Source, SourceFormat: v.SourceFormat, Content: v.Compiled,
		ContentHash: v.ContentHash, RulebookName: v.Name, Status: v.Status, GitCommit: v.GitCommit, Imports: v.Imports,
		ProcessSummary: v.ProcessSummary,
	}
	if v.Origin != nil {
		out.Origin = *v.Origin
	}
	if v.CreatedBy != nil {
		out.CreatedBy = *v.CreatedBy
	}
	return out
}

func (c client) fetchRulebookVersion(ctx context.Context, name string, version int, status string) (rulebookDetailDTO, error) {
	vars := map[string]any{"name": name}
	if version > 0 {
		vars["version"] = version
	}
	if status != "" {
		vars["status"] = status
	}
	raw, err := c.graphql(ctx, rulebookQuery, vars)
	if err != nil {
		return rulebookDetailDTO{}, err
	}
	var data struct {
		Rulebook struct {
			Rulebook rulebookRulebookDTO  `json:"rulebook"`
			Version  graphRulebookVersion `json:"version"`
			Reach    *rulebookReachDTO    `json:"reach"`
		} `json:"rulebook"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return rulebookDetailDTO{}, err
	}
	return rulebookDetailDTO{
		Rulebook: data.Rulebook.Rulebook,
		Version:  data.Rulebook.Version.dto(),
		Reach:    data.Rulebook.Reach,
	}, nil
}

// rulebookNames lists every rulebook name in the company, a page at a time.
func (c client) rulebookNames(ctx context.Context) ([]string, error) {
	const page = 200
	var names []string
	for offset := 0; ; offset += page {
		raw, err := c.graphql(ctx, rulebookNamesQuery, map[string]any{"limit": page, "offset": offset})
		if err != nil {
			return nil, err
		}
		var data struct {
			Rulebooks struct {
				TotalCount int `json:"totalCount"`
				Items      []struct {
					Name string `json:"name"`
				} `json:"items"`
			} `json:"rulebooks"`
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, err
		}
		for _, item := range data.Rulebooks.Items {
			names = append(names, item.Name)
		}
		if len(data.Rulebooks.Items) < page || len(names) >= data.Rulebooks.TotalCount {
			return names, nil
		}
	}
}

func (c client) rulebookReach(ctx context.Context, name string) (rulebookReachDTO, error) {
	raw, err := c.graphql(ctx, rulebookReachQuery, map[string]any{"name": name})
	if err != nil {
		return rulebookReachDTO{}, err
	}
	var data struct {
		Reach rulebookReachDTO `json:"rulebookReach"`
	}
	err = json.Unmarshal(raw, &data)
	return data.Reach, err
}

func (c client) rulebookSharingImpact(ctx context.Context, name, sharing string, teams []string) ([]rulebookImporterDTO, error) {
	vars := map[string]any{
		"name":    name,
		"sharing": sharing,
	}
	if len(teams) > 0 {
		vars["teams"] = teams
	}
	raw, err := c.graphql(ctx, rulebookSharingImpactQuery, vars)
	if err != nil {
		return nil, err
	}
	var data struct {
		Impact []rulebookImporterDTO `json:"rulebookSharingImpact"`
	}
	err = json.Unmarshal(raw, &data)
	return data.Impact, err
}

func (c client) rulebookIDByName(ctx context.Context, name string) (string, error) {
	raw, err := c.graphql(ctx, `query RulebookID($name: String) { rulebook(name: $name) { rulebook { id } } }`, map[string]any{"name": name})
	if err != nil {
		return "", err
	}
	var data struct {
		Rulebook struct {
			Rulebook struct {
				ID string `json:"id"`
			} `json:"rulebook"`
		} `json:"rulebook"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", err
	}
	return data.Rulebook.Rulebook.ID, nil
}

func (c client) rulebookTest(ctx context.Context, input map[string]any) (backtestRespDTO, error) {
	raw, err := c.graphql(ctx, rulebookTestQuery, map[string]any{"input": input})
	if err != nil {
		return backtestRespDTO{}, err
	}
	var data struct {
		Test backtestRespDTO `json:"rulebookTest"`
	}
	err = json.Unmarshal(raw, &data)
	return data.Test, err
}

func (c client) rulesSdk(ctx context.Context) (types, etag string, err error) {
	raw, err := c.graphql(ctx, rulesSdkQuery, nil)
	if err != nil {
		return "", "", err
	}
	var data struct {
		Sdk struct {
			Etag  string `json:"etag"`
			Types string `json:"types"`
		} `json:"rulesSdk"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", "", err
	}
	return data.Sdk.Types, data.Sdk.Etag, nil
}

// rulebooksRead runs the read actions of the rulebooks group: list, get and versions.
func (c client) rulebooksRead(ctx context.Context, action, id, search string, limit, offset, version int) (json.RawMessage, error) {
	switch action {
	case "list":
		vars := map[string]any{"limit": limit, "offset": offset}
		if strings.TrimSpace(search) != "" {
			vars["search"] = search
		}
		return c.graphql(ctx, `query($search: String, $limit: Int, $offset: Int) {
  rulebooks(search: $search, limit: $limit, offset: $offset) {
    totalCount items { id name description latestVersion liveVersion isOwner createdAt updatedAt }
  }
}`, vars)
	case "get":
		vars := map[string]any{"id": id}
		if version > 0 {
			vars["version"] = version
		}
		return c.graphql(ctx, `query($id: ID, $version: Int) {
  rulebook(id: $id, version: $version) {
    rulebook { id name description latestVersion liveVersion isOwner processSummary { `+rulebookProcessSummaryFields+` } createdAt updatedAt }
    version { `+rulebookVersionFields+` rules { name description severity on before } createdAt publishedAt publishedBy }
    reach { followingLatest { name version status pinnedVersion } pinned { name version status pinnedVersion } hiddenImporters }
  }
}`, vars)
	default: // versions
		return c.graphql(ctx, `query($id: ID) {
  rulebookVersions(id: $id) {
    rulebook { id name description latestVersion liveVersion isOwner createdAt updatedAt }
    versions { id version status origin gitCommit contentHash createdAt createdBy publishedAt publishedBy imports { name version } }
    reach { followingLatest { name version status pinnedVersion } pinned { name version status pinnedVersion } hiddenImporters }
  }
}`, map[string]any{"id": id})
	}
}
