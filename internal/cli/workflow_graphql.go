package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// Workflow reads and the dynamic Flow Graph go through GraphQL (/graphql),
// matching rule_graphql.go and profile_graphql.go; writes & test execution go
// through the Engine REST API (/v1/workflows/...), and types via GET /workflows/sdk.

type workflowTeamDTO struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

type workflowDefDTO struct {
	ID            string           `json:"id"`
	Name          string           `json:"name"`
	Description   string           `json:"description,omitempty"`
	LatestVersion int              `json:"latestVersion"`
	LiveVersion   *int             `json:"liveVersion,omitempty"`
	Team          *workflowTeamDTO `json:"team,omitempty"`
	CreatedBy     string           `json:"createdBy"`
	CreatedAt     string           `json:"createdAt,omitempty"`
	UpdatedAt     string           `json:"updatedAt,omitempty"`
}

type workflowVersionDTO struct {
	ID            string   `json:"id"`
	WorkflowID    string   `json:"workflowId"`
	Name          string   `json:"name"`
	Version       int      `json:"version"`
	Status        string   `json:"status"`
	Origin        string   `json:"origin,omitempty"`
	GitCommit     *string  `json:"gitCommit,omitempty"`
	Source        string   `json:"source"`
	Compiled      string   `json:"compiled,omitempty"`
	ContentHash   string   `json:"contentHash"`
	DeclaredSteps []string `json:"declaredSteps"`
	CreatedBy     string   `json:"createdBy"`
	PublishedAt   *string  `json:"publishedAt,omitempty"`
	PublishedBy   *string  `json:"publishedBy,omitempty"`
	CreatedAt     string   `json:"createdAt,omitempty"`
}

type workflowDetailDTO struct {
	Workflow workflowDefDTO     `json:"workflow"`
	Version  workflowVersionDTO `json:"version"`
}

type workflowListDTO struct {
	Items      []workflowDefDTO `json:"items"`
	TotalCount int              `json:"totalCount"`
}

type workflowSyncRequest struct {
	Source      string  `json:"source"`
	Compiled    string  `json:"compiled"`
	BaseVersion *int    `json:"baseVersion,omitempty"`
	Publish     bool    `json:"publish"`
	Force       bool    `json:"force"`
	Team        string  `json:"team,omitempty"`
	Origin      string  `json:"origin,omitempty"`
	GitCommit   *string `json:"gitCommit,omitempty"`
}

type workflowSyncRespDTO struct {
	Workflow  workflowDefDTO     `json:"workflow"`
	Version   workflowVersionDTO `json:"version"`
	Created   bool               `json:"created"`
	Unchanged bool               `json:"unchanged"`
}

type workflowConflictDTO struct {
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

type workflowTestStepDTO struct {
	Seq            int               `json:"seq"`
	StepName       string            `json:"stepName"`
	IdempotencyKey string            `json:"idempotencyKey"`
	Context        map[string]any    `json:"context"`
	Refs           map[string]string `json:"refs,omitempty"`
}

type workflowTestHTTPCallDTO struct {
	Seq       int    `json:"seq"`
	StepName  string `json:"stepName"`
	Method    string `json:"method"`
	URL       string `json:"url"`
	Status    int    `json:"status,omitempty"`
	Mocked    bool   `json:"mocked,omitempty"`
	Simulated bool   `json:"simulated,omitempty"`
	Error     string `json:"error,omitempty"`
}

type workflowTestFusedCallDTO struct {
	Seq            int    `json:"seq"`
	StepName       string `json:"stepName"`
	CallIdx        int    `json:"callIdx,omitempty"`
	Operation      string `json:"operation"`
	Kind           string `json:"kind,omitempty"`
	AppID          string `json:"appId,omitempty"`
	IdempotencyKey string `json:"idempotencyKey"`
	Status         int    `json:"status,omitempty"`
	Mocked         bool   `json:"mocked,omitempty"`
	Simulated      bool   `json:"simulated,omitempty"`
	Error          string `json:"error,omitempty"`
}

type workflowTestRespDTO struct {
	Workflow         string                     `json:"workflow"`
	DeclaredSteps    []string                   `json:"declaredSteps"`
	DeclaredFusedOps []string                   `json:"declaredFusedOps,omitempty"`
	Steps            []workflowTestStepDTO      `json:"steps"`
	HTTPCalls        []workflowTestHTTPCallDTO  `json:"httpCalls"`
	FusedCalls       []workflowTestFusedCallDTO `json:"fusedCalls"`
	ExtractedRefs    map[string]string          `json:"extractedRefs,omitempty"`
	DurationMs       int64                      `json:"durationMs"`
	Error            string                     `json:"error,omitempty"`
}

type workflowRunStepDTO struct {
	RunID          string          `json:"runId"`
	Seq            int             `json:"seq"`
	StepName       string          `json:"stepName"`
	IdempotencyKey string          `json:"idempotencyKey"`
	Status         string          `json:"status"`
	Output         json.RawMessage `json:"output,omitempty"`
	Context        json.RawMessage `json:"context,omitempty"`
	Refs           json.RawMessage `json:"refs,omitempty"`
	Error          string          `json:"error,omitempty"`
	CreatedAt      string          `json:"createdAt"`
}

type workflowRunDTO struct {
	ID              string               `json:"id"`
	WorkflowID      string               `json:"workflowId"`
	WorkflowName    string               `json:"workflowName"`
	WorkflowVersion int                  `json:"workflowVersion"`
	TriggerThreadID string               `json:"triggerThreadId"`
	TargetThreadID  *string              `json:"targetThreadId,omitempty"`
	TriggerType     string               `json:"triggerType"`
	TriggerEventID  string               `json:"triggerEventId"`
	TriggerPayload  json.RawMessage      `json:"triggerPayload,omitempty"`
	CausationDepth  int                  `json:"causationDepth"`
	Status          string               `json:"status"`
	AttemptCount    int                  `json:"attemptCount"`
	Error           string               `json:"error,omitempty"`
	StartedAt       *string              `json:"startedAt,omitempty"`
	CompletedAt     *string              `json:"completedAt,omitempty"`
	CreatedAt       string               `json:"createdAt"`
	Steps           []workflowRunStepDTO `json:"steps,omitempty"`
}

type flowGraphNodeDTO struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"`
	Label    string         `json:"label"`
	Contract string         `json:"contract,omitempty"`
	Status   string         `json:"status,omitempty"`
	Version  int            `json:"version,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

type flowGraphEdgeDTO struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Kind     string `json:"kind"`
	Label    string `json:"label,omitempty"`
	Contract string `json:"contract,omitempty"`
}

type flowGraphWarningDTO struct {
	Code     string   `json:"code"`
	Severity string   `json:"severity"`
	Message  string   `json:"message"`
	Nodes    []string `json:"nodes,omitempty"`
}

type flowGraphSummaryDTO struct {
	Rulebooks int `json:"rulebooks"`
	Rules     int `json:"rules"`
	Workflows int `json:"workflows"`
	Inputs    int `json:"inputs"`
	Steps     int `json:"steps"`
}

type workflowFlowGraphDTO struct {
	Contract      string                `json:"contract,omitempty"`
	IncludeDrafts bool                  `json:"includeDrafts"`
	Nodes         []flowGraphNodeDTO    `json:"nodes"`
	Edges         []flowGraphEdgeDTO    `json:"edges"`
	Warnings      []flowGraphWarningDTO `json:"warnings"`
	Summary       flowGraphSummaryDTO   `json:"summary"`
}

const workflowsSdkQuery = `query WorkflowsSdk { workflowsSdk { etag types } }`

const workflowsListQuery = `query Workflows($search: String, $team: String, $limit: Int, $offset: Int) {
  workflows(search: $search, team: $team, limit: $limit, offset: $offset) {
    totalCount
    items {
      id name description latestVersion liveVersion createdBy createdAt updatedAt
      team { id name slug }
    }
  }
}`

const workflowDetailQuery = `query Workflow($name: String!, $version: Int, $status: String) {
  workflow(name: $name, version: $version, status: $status) {
    workflow {
      id name description latestVersion liveVersion createdBy createdAt updatedAt
      team { id name slug }
    }
    version {
      id workflowId name version status origin gitCommit source compiled contentHash
      declaredSteps createdBy publishedAt publishedBy createdAt
    }
  }
}`

const workflowRunsQuery = `query WorkflowRuns($workflow: String, $threadId: String, $status: String, $limit: Int) {
  workflowRuns(workflow: $workflow, threadId: $threadId, status: $status, limit: $limit) {
    id workflowId workflowName workflowVersion triggerThreadId targetThreadId
    triggerType triggerEventId triggerPayload causationDepth status attemptCount
    error startedAt completedAt createdAt
    steps { runId seq stepName idempotencyKey status output context refs error createdAt }
  }
}`

const workflowFlowGraphQuery = `query WorkflowFlowGraph($contract: String, $includeDrafts: Boolean) {
  workflowFlowGraph(contract: $contract, includeDrafts: $includeDrafts) {
    contract includeDrafts
    nodes { id kind label contract status version metadata }
    edges { from to kind label contract }
    warnings { code severity message nodes }
    summary { rulebooks rules workflows inputs steps }
  }
}`

func (c client) workflowsSdk(ctx context.Context) (types, etag string, err error) {
	status, headers, body, err := c.requestRaw(ctx, "GET", "/workflows/sdk", "", nil)
	if err == nil && status >= 200 && status < 300 && strings.TrimSpace(string(body)) != "" {
		return string(body), headers.Get("ETag"), nil
	}
	raw, gErr := c.graphql(ctx, workflowsSdkQuery, nil)
	if gErr != nil {
		if err != nil {
			return "", "", err
		}
		return "", "", gErr
	}
	var data struct {
		Sdk struct {
			Etag  string `json:"etag"`
			Types string `json:"types"`
		} `json:"workflowsSdk"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", "", err
	}
	return data.Sdk.Types, data.Sdk.Etag, nil
}

func (c client) workflowNames(ctx context.Context) ([]string, error) {
	const page = 200
	var names []string
	for offset := 0; ; offset += page {
		raw, err := c.graphql(ctx, workflowsListQuery, map[string]any{"limit": page, "offset": offset})
		if err != nil {
			return nil, err
		}
		var data struct {
			Workflows workflowListDTO `json:"workflows"`
		}
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, err
		}
		for _, it := range data.Workflows.Items {
			names = append(names, it.Name)
		}
		if len(data.Workflows.Items) < page || len(names) >= data.Workflows.TotalCount {
			return names, nil
		}
	}
}

func (c client) fetchWorkflowVersion(ctx context.Context, name string, version int, status string) (workflowDetailDTO, error) {
	vars := map[string]any{"name": name}
	if version > 0 {
		vars["version"] = version
	}
	if status != "" {
		vars["status"] = status
	}
	raw, err := c.graphql(ctx, workflowDetailQuery, vars)
	if err != nil {
		return workflowDetailDTO{}, err
	}
	var data struct {
		Workflow workflowDetailDTO `json:"workflow"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return workflowDetailDTO{}, err
	}
	return data.Workflow, nil
}

func (c client) fetchWorkflowRuns(ctx context.Context, name, threadID, status string, limit int) ([]workflowRunDTO, error) {
	vars := map[string]any{}
	if strings.TrimSpace(name) != "" {
		vars["workflow"] = strings.TrimSpace(name)
	}
	if strings.TrimSpace(threadID) != "" {
		vars["threadId"] = strings.TrimSpace(threadID)
	}
	if strings.TrimSpace(status) != "" {
		vars["status"] = strings.TrimSpace(status)
	}
	if limit > 0 {
		vars["limit"] = limit
	}
	raw, err := c.graphql(ctx, workflowRunsQuery, vars)
	if err != nil {
		return nil, err
	}
	var data struct {
		Runs []workflowRunDTO `json:"workflowRuns"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	return data.Runs, nil
}

func (c client) fetchWorkflowFlowGraph(ctx context.Context, contract string, includeDrafts bool) (workflowFlowGraphDTO, error) {
	vars := map[string]any{"includeDrafts": includeDrafts}
	if strings.TrimSpace(contract) != "" {
		vars["contract"] = strings.TrimSpace(contract)
	}
	raw, err := c.graphql(ctx, workflowFlowGraphQuery, vars)
	if err != nil {
		return workflowFlowGraphDTO{}, err
	}
	var data struct {
		Graph workflowFlowGraphDTO `json:"workflowFlowGraph"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return workflowFlowGraphDTO{}, err
	}
	return data.Graph, nil
}

func (c client) workflowTest(ctx context.Context, payload map[string]any) (workflowTestRespDTO, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return workflowTestRespDTO{}, err
	}
	raw, err := c.request(ctx, "POST", "/v1/workflows/test", "application/json", body)
	if err != nil {
		return workflowTestRespDTO{}, err
	}
	var resp workflowTestRespDTO
	if err := json.Unmarshal(raw, &resp); err != nil {
		return workflowTestRespDTO{}, err
	}
	return resp, nil
}

func (c client) workflowPublish(ctx context.Context, name string, version int) (workflowDetailDTO, error) {
	body, err := json.Marshal(map[string]string{"status": "live"})
	if err != nil {
		return workflowDetailDTO{}, err
	}
	path := fmt.Sprintf("/v1/workflows/%s/versions/%d/status", url.PathEscape(name), version)
	raw, err := c.request(ctx, "POST", path, "application/json", body)
	if err != nil {
		return workflowDetailDTO{}, err
	}
	var resp workflowDetailDTO
	if err := json.Unmarshal(raw, &resp); err != nil {
		return workflowDetailDTO{}, err
	}
	return resp, nil
}
