package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Profile reads and backtests go through GraphQL; writes (sync, status
// transitions) go through the Engine REST API.

type profileTeamDTO struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

type profileDefinitionDTO struct {
	ID            string          `json:"id"`
	Slug          string          `json:"slug"`
	Name          string          `json:"name"`
	Description   string          `json:"description,omitempty"`
	Refs          []string        `json:"refs,omitempty"`
	Status        string          `json:"status,omitempty"`
	LatestVersion int             `json:"latestVersion"`
	LiveVersion   *int            `json:"liveVersion,omitempty"`
	Team          *profileTeamDTO `json:"team,omitempty"`
	CreatedAt     string          `json:"createdAt,omitempty"`
	UpdatedAt     string          `json:"updatedAt,omitempty"`
}

type profileMetricDefDTO struct {
	Key      string          `json:"key"`
	Label    string          `json:"label"`
	Unit     string          `json:"unit,omitempty"`
	QueryAst json.RawMessage `json:"queryAst,omitempty"`
}

type profileVersionDTO struct {
	ID          string                `json:"id"`
	Slug        string                `json:"slug"`
	Version     int                   `json:"version"`
	Status      string                `json:"status"`
	Origin      string                `json:"origin,omitempty"`
	GitCommit   *string               `json:"gitCommit,omitempty"`
	Source      string                `json:"source,omitempty"`
	Compiled    string                `json:"compiled,omitempty"`
	ContentHash string                `json:"contentHash,omitempty"`
	Refs        []string              `json:"refs,omitempty"`
	Metrics     []profileMetricDefDTO `json:"metrics,omitempty"`
	Overview    json.RawMessage       `json:"overview,omitempty"`
	CreatedAt   string                `json:"createdAt,omitempty"`
	CreatedBy   string                `json:"createdBy,omitempty"`
	PublishedAt *string               `json:"publishedAt,omitempty"`
	PublishedBy *string               `json:"publishedBy,omitempty"`
}

type profileDetailDTO struct {
	Profile profileDefinitionDTO `json:"profile"`
	Version profileVersionDTO    `json:"version"`
}

type profileDefinitionListDTO struct {
	Items      []profileDefinitionDTO `json:"items"`
	TotalCount int                    `json:"totalCount"`
}

type profileVersionsDTO struct {
	Profile  profileDefinitionDTO `json:"profile"`
	Versions []profileVersionDTO  `json:"versions"`
}

type profileBacktestMetricDTO struct {
	Key          string `json:"key"`
	Label        string `json:"label"`
	Unit         string `json:"unit,omitempty"`
	SQL          string `json:"sql,omitempty"`
	ExplainOk    bool   `json:"explainOk"`
	ExplainError string `json:"explainError,omitempty"`
}

type profileBacktestEntityMetricDTO struct {
	Key       string          `json:"key"`
	Label     string          `json:"label"`
	Value     json.RawMessage `json:"value,omitempty"`
	LiveValue json.RawMessage `json:"liveValue,omitempty"`
	Changed   bool            `json:"changed"`
	Error     string          `json:"error,omitempty"`
}

type profileBacktestEntityDTO struct {
	RefValue     string                           `json:"refValue"`
	ProfileID    string                           `json:"profileId,omitempty"`
	ExistsInLive bool                             `json:"existsInLive"`
	Name         string                           `json:"name,omitempty"`
	Metrics      []profileBacktestEntityMetricDTO `json:"metrics,omitempty"`
}

type profileBacktestDTO struct {
	Slug                string                     `json:"slug"`
	Name                string                     `json:"name"`
	Refs                []string                   `json:"refs,omitempty"`
	Range               string                     `json:"range"`
	LiveVersion         *int                       `json:"liveVersion,omitempty"`
	EntitiesMatched     int                        `json:"entitiesMatched"`
	ExistingProfiles    int                        `json:"existingProfiles"`
	WouldCreateProfiles int                        `json:"wouldCreateProfiles"`
	Metrics             []profileBacktestMetricDTO `json:"metrics,omitempty"`
	Entities            []profileBacktestEntityDTO `json:"entities,omitempty"`
	OverviewValid       bool                       `json:"overviewValid"`
	Warnings            []string                   `json:"warnings,omitempty"`
}

type profileSyncRequest struct {
	Source      string  `json:"source"`
	Compiled    string  `json:"compiled"`
	BaseVersion *int    `json:"baseVersion,omitempty"`
	Publish     bool    `json:"publish"`
	Force       bool    `json:"force"`
	Team        string  `json:"team,omitempty"`
	Origin      string  `json:"origin,omitempty"`
	GitCommit   *string `json:"gitCommit,omitempty"`
}

type profileSyncRespDTO struct {
	Profile   profileDefinitionDTO `json:"profile"`
	Version   profileVersionDTO    `json:"version"`
	Created   bool                 `json:"created"`
	Unchanged bool                 `json:"unchanged"`
}

type profileConflictDTO struct {
	Message             string  `json:"message"`
	ExpectedBaseVersion int     `json:"expectedBaseVersion"`
	RemoteLatestVersion int     `json:"remoteLatestVersion"`
	RemoteLiveVersion   *int    `json:"remoteLiveVersion,omitempty"`
	RemoteSource        string  `json:"remoteSource"`
	RemoteContentHash   string  `json:"remoteContentHash"`
	RemoteStatus        string  `json:"remoteStatus"`
	RemoteOrigin        string  `json:"remoteOrigin"`
	RemoteCreatedBy     string  `json:"remoteCreatedBy"`
	RemoteGitCommit     *string `json:"remoteGitCommit,omitempty"`
}

const profilesSdkQuery = `query ProfilesSdk { profilesSdk { etag types } }`

const profileDefinitionsQuery = `query ProfileDefinitions($search: String, $team: String, $limit: Int, $offset: Int) {
  profileDefinitions(search: $search, team: $team, limit: $limit, offset: $offset) {
    totalCount
    items {
      id slug name description refs status latestVersion liveVersion
      team { id name slug }
      createdAt updatedAt
    }
  }
}`

const profileDefinitionQuery = `query ProfileDefinition($slug: String!, $version: Int, $status: String) {
  profileDefinition(slug: $slug, version: $version, status: $status) {
    profile {
      id slug name description refs status latestVersion liveVersion
      team { id name slug }
      createdAt updatedAt
    }
    version {
      id slug version status origin gitCommit source compiled contentHash refs
      metrics { key label unit queryAst }
      overview createdAt createdBy publishedAt publishedBy
    }
  }
}`

const profileVersionsQuery = `query ProfileVersions($slug: String!) {
  profileVersions(slug: $slug) {
    profile {
      id slug name description refs status latestVersion liveVersion
      team { id name slug }
      createdAt updatedAt
    }
    versions {
      id slug version status origin gitCommit contentHash refs
      metrics { key label unit queryAst }
      overview createdAt createdBy publishedAt publishedBy
    }
  }
}`

const profileTestQuery = `query ProfileTest($input: ProfileTestInput!) {
  profileTest(input: $input) {
    slug name refs range liveVersion
    entitiesMatched existingProfiles wouldCreateProfiles
    metrics { key label unit sql explainOk explainError }
    entities {
      refValue profileId existsInLive name
      metrics { key label value liveValue changed error }
    }
    overviewValid warnings
  }
}`

func (c client) profilesSdk(ctx context.Context) (types, etag string, err error) {
	raw, err := c.graphql(ctx, profilesSdkQuery, nil)
	if err != nil {
		return "", "", err
	}
	var data struct {
		Sdk struct {
			Etag  string `json:"etag"`
			Types string `json:"types"`
		} `json:"profilesSdk"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", "", err
	}
	return data.Sdk.Types, data.Sdk.Etag, nil
}

func (c client) profileDefinitions(ctx context.Context, search, team string, limit, offset int) (profileDefinitionListDTO, error) {
	vars := map[string]any{"limit": limit, "offset": offset}
	if strings.TrimSpace(search) != "" {
		vars["search"] = strings.TrimSpace(search)
	}
	if strings.TrimSpace(team) != "" {
		vars["team"] = strings.TrimSpace(team)
	}
	raw, err := c.graphql(ctx, profileDefinitionsQuery, vars)
	if err != nil {
		return profileDefinitionListDTO{}, err
	}
	var data struct {
		ProfileDefinitions profileDefinitionListDTO `json:"profileDefinitions"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return profileDefinitionListDTO{}, err
	}
	return data.ProfileDefinitions, nil
}

// profileSlugs lists every profile definition slug accessible to the caller, a page at a time.
func (c client) profileSlugs(ctx context.Context) ([]string, error) {
	const page = 200
	var slugs []string
	for offset := 0; ; offset += page {
		list, err := c.profileDefinitions(ctx, "", "", page, offset)
		if err != nil {
			return nil, err
		}
		for _, item := range list.Items {
			slugs = append(slugs, item.Slug)
		}
		if len(list.Items) < page || len(slugs) >= list.TotalCount {
			return slugs, nil
		}
	}
}

func (c client) profileDefinition(ctx context.Context, slug string, version int, status string) (profileDetailDTO, error) {
	vars := map[string]any{"slug": slug}
	if version > 0 {
		vars["version"] = version
	}
	if status != "" {
		vars["status"] = status
	}
	raw, err := c.graphql(ctx, profileDefinitionQuery, vars)
	if err != nil {
		return profileDetailDTO{}, err
	}
	var data struct {
		ProfileDefinition profileDetailDTO `json:"profileDefinition"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return profileDetailDTO{}, err
	}
	return data.ProfileDefinition, nil
}

func (c client) profileVersions(ctx context.Context, slug string) (profileVersionsDTO, error) {
	raw, err := c.graphql(ctx, profileVersionsQuery, map[string]any{"slug": slug})
	if err != nil {
		return profileVersionsDTO{}, err
	}
	var data struct {
		ProfileVersions profileVersionsDTO `json:"profileVersions"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return profileVersionsDTO{}, err
	}
	return data.ProfileVersions, nil
}

func (c client) profileTest(ctx context.Context, input map[string]any) (profileBacktestDTO, error) {
	raw, err := c.graphql(ctx, profileTestQuery, map[string]any{"input": input})
	if err != nil {
		return profileBacktestDTO{}, err
	}
	var data struct {
		ProfileTest profileBacktestDTO `json:"profileTest"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return profileBacktestDTO{}, err
	}
	return data.ProfileTest, nil
}

func (c client) syncProfile(ctx context.Context, req profileSyncRequest) (profileSyncRespDTO, *profileConflictDTO, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return profileSyncRespDTO{}, nil, err
	}
	status, _, data, err := c.requestRaw(ctx, "POST", "/v1/profiles/sync", "application/json", body)
	if err != nil {
		return profileSyncRespDTO{}, nil, err
	}
	if status == 409 {
		var conflict profileConflictDTO
		if json.Unmarshal(data, &conflict) == nil && (conflict.RemoteLatestVersion > 0 || conflict.Message != "") {
			return profileSyncRespDTO{}, &conflict, nil
		}
		return profileSyncRespDTO{}, nil, fmt.Errorf("Engine HTTP 409: %s", redact(string(data), c.key))
	}
	if status < 200 || status >= 300 {
		return profileSyncRespDTO{}, nil, fmt.Errorf("Engine HTTP %d: %s", status, redact(string(data), c.key))
	}
	var resp profileSyncRespDTO
	if err := json.Unmarshal(data, &resp); err != nil {
		return profileSyncRespDTO{}, nil, fmt.Errorf("decode profile sync response: %w", err)
	}
	return resp, nil, nil
}

func (c client) transitionProfileVersionStatus(ctx context.Context, slug string, version int, status string) (profileDetailDTO, error) {
	body, err := json.Marshal(map[string]string{"status": status})
	if err != nil {
		return profileDetailDTO{}, err
	}
	path := "/v1/profiles/" + url.PathEscape(slug) + "/versions/" + strconv.Itoa(version) + "/status"
	raw, err := c.request(ctx, "POST", path, "application/json", body)
	if err != nil {
		return profileDetailDTO{}, err
	}
	var resp profileDetailDTO
	if err := json.Unmarshal(raw, &resp); err != nil {
		return profileDetailDTO{}, fmt.Errorf("decode profile status response: %w", err)
	}
	return resp, nil
}
