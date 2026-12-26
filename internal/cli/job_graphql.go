package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// Job reads and the dynamic Flow Graph go through GraphQL (/graphql),
// matching rule_graphql.go and profile_graphql.go; writes & test execution go
// through the Engine REST API (/v1/jobs/...), and types via GET /jobs/sdk.

type jobTeamDTO struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

type jobDefDTO struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Kind          string          `json:"kind,omitempty"`
	Mode          string          `json:"mode,omitempty"`
	Enabled       *bool           `json:"enabled,omitempty"`
	Tags          []string        `json:"tags,omitempty"`
	ScheduleCron  string          `json:"scheduleCron,omitempty"`
	Timezone      string          `json:"timezone,omitempty"`
	Description   string          `json:"description,omitempty"`
	LatestVersion int             `json:"latestVersion"`
	LiveVersion   *int            `json:"liveVersion,omitempty"`
	Team          *jobTeamDTO     `json:"team,omitempty"`
	Services      []string        `json:"services,omitempty"`
	OnlineWorkers int             `json:"onlineWorkers,omitempty"`
	WorkerVersion string          `json:"workerVersion,omitempty"`
	LastSeenAt    *string         `json:"lastSeenAt,omitempty"`
	InputSchema   json.RawMessage `json:"inputSchema,omitempty"`
	CreatedBy     string          `json:"createdBy"`
	CreatedAt     string          `json:"createdAt,omitempty"`
	UpdatedAt     string          `json:"updatedAt,omitempty"`
}

type jobVersionDTO struct {
	ID            string   `json:"id"`
	JobID         string   `json:"jobId"`
	Name          string   `json:"name"`
	Mode          string   `json:"mode,omitempty"`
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

type jobDetailDTO struct {
	Job     jobDefDTO     `json:"job"`
	Version jobVersionDTO `json:"version"`
}

type jobListDTO struct {
	Items      []jobDefDTO `json:"items"`
	TotalCount int         `json:"totalCount"`
}

type jobSyncRequest struct {
	Source      string  `json:"source"`
	Compiled    string  `json:"compiled"`
	BaseVersion *int    `json:"baseVersion,omitempty"`
	Publish     bool    `json:"publish"`
	Force       bool    `json:"force"`
	Team        string  `json:"team,omitempty"`
	Origin      string  `json:"origin,omitempty"`
	GitCommit   *string `json:"gitCommit,omitempty"`
}

type jobSyncRespDTO struct {
	Job       jobDefDTO     `json:"job"`
	Version   jobVersionDTO `json:"version"`
	Created   bool          `json:"created"`
	Unchanged bool          `json:"unchanged"`
}

type jobConflictDTO struct {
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

type jobTestStepDTO struct {
	Seq            int               `json:"seq"`
	StepName       string            `json:"stepName"`
	IdempotencyKey string            `json:"idempotencyKey"`
	Context        map[string]any    `json:"context"`
	Refs           map[string]string `json:"refs,omitempty"`
}

type jobTestHTTPCallDTO struct {
	Seq       int    `json:"seq"`
	StepName  string `json:"stepName"`
	Method    string `json:"method"`
	URL       string `json:"url"`
	Status    int    `json:"status,omitempty"`
	Mocked    bool   `json:"mocked,omitempty"`
	Simulated bool   `json:"simulated,omitempty"`
	Error     string `json:"error,omitempty"`
}

type jobTestFusedCallDTO struct {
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

type jobTestResolvedSourceDTO struct {
	Kind        string   `json:"kind"`
	Target      string   `json:"target"`
	Provider    string   `json:"provider,omitempty"`
	Load        string   `json:"load,omitempty"`
	Paths       []string `json:"paths,omitempty"`
	PageIDs     []string `json:"pageIds,omitempty"`
	Ref         string   `json:"ref,omitempty"`
	Summary     string   `json:"summary,omitempty"`
	ContentHash string   `json:"contentHash,omitempty"`
	ByteSize    int      `json:"byteSize,omitempty"`
	Truncated   bool     `json:"truncated,omitempty"`
	Simulated   bool     `json:"simulated,omitempty"`
	Error       string   `json:"error,omitempty"`
}

type jobTestDecisionCallDTO struct {
	StepName        string                     `json:"stepName,omitempty"`
	Name            string                     `json:"name,omitempty"`
	QuestionKeys    []string                   `json:"questionKeys,omitempty"`
	QuestionHash    string                     `json:"questionHash,omitempty"`
	InputHash       string                     `json:"inputHash,omitempty"`
	Model           string                     `json:"model,omitempty"`
	Cached          bool                       `json:"cached,omitempty"`
	Unavailable     bool                       `json:"unavailable,omitempty"`
	DryRun          bool                       `json:"dryRun,omitempty"`
	Mocked          bool                       `json:"mocked,omitempty"`
	Output          json.RawMessage            `json:"output,omitempty"`
	ResolvedSources []jobTestResolvedSourceDTO `json:"resolvedSources,omitempty"`
	Error           string                     `json:"error,omitempty"`
	DurationMs      int64                      `json:"durationMs"`
}

type jobTestRespDTO struct {
	Job              string                     `json:"job"`
	DeclaredTriggers []string                   `json:"declaredTriggers,omitempty"`
	DeclaredSteps    []string                   `json:"declaredSteps"`
	DeclaredFusedOps []string                   `json:"declaredFusedOps,omitempty"`
	Steps            []jobTestStepDTO           `json:"steps"`
	HTTPCalls        []jobTestHTTPCallDTO       `json:"httpCalls"`
	FusedCalls       []jobTestFusedCallDTO      `json:"fusedCalls"`
	DecisionCalls    []jobTestDecisionCallDTO   `json:"decisionCalls,omitempty"`
	ResolvedSources  []jobTestResolvedSourceDTO `json:"resolvedSources,omitempty"`
	ExtractedRefs    map[string]string          `json:"extractedRefs,omitempty"`
	DurationMs       int64                      `json:"durationMs"`
	Error            string                     `json:"error,omitempty"`
}

type jobRunStepDTO struct {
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

type jobRunDTO struct {
	ID              string          `json:"id"`
	Kind            string          `json:"kind,omitempty"`
	JobID           string          `json:"jobId"`
	JobName         string          `json:"jobName"`
	JobVersion      int             `json:"jobVersion"`
	TriggerThreadID string          `json:"triggerThreadId"`
	TargetThreadID  *string         `json:"targetThreadId,omitempty"`
	TriggerType     string          `json:"triggerType"`
	TriggerEventID  string          `json:"triggerEventId"`
	TriggerPayload  json.RawMessage `json:"triggerPayload,omitempty"`
	CausationDepth  int             `json:"causationDepth"`
	Status          string          `json:"status"`
	AttemptCount    int             `json:"attemptCount"`
	Error           string          `json:"error,omitempty"`
	StartedAt       *string         `json:"startedAt,omitempty"`
	CompletedAt     *string         `json:"completedAt,omitempty"`
	CreatedAt       string          `json:"createdAt"`
	Steps           []jobRunStepDTO `json:"steps,omitempty"`
}

type flowGraphNodeDTO struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"`
	Label    string         `json:"label"`
	Rulebook string         `json:"rulebook,omitempty"`
	Status   string         `json:"status,omitempty"`
	Version  int            `json:"version,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

type flowGraphEdgeDTO struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Kind     string `json:"kind"`
	Label    string `json:"label,omitempty"`
	Rulebook string `json:"rulebook,omitempty"`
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
	Jobs      int `json:"jobs"`
	Inputs    int `json:"inputs"`
	Steps     int `json:"steps"`
}

type jobFlowGraphDTO struct {
	Rulebook      string                `json:"rulebook,omitempty"`
	IncludeDrafts bool                  `json:"includeDrafts"`
	Nodes         []flowGraphNodeDTO    `json:"nodes"`
	Edges         []flowGraphEdgeDTO    `json:"edges"`
	Warnings      []flowGraphWarningDTO `json:"warnings"`
	Summary       flowGraphSummaryDTO   `json:"summary"`
}

const jobsSdkQuery = `query JobsSdk { jobsSdk { etag types } }`

const jobDefFields = `id name kind mode enabled tags scheduleCron timezone description latestVersion liveVersion
      services onlineWorkers workerVersion lastSeenAt inputSchema
      createdBy createdAt updatedAt
      team { id name slug }`

const jobsListQuery = `query Jobs($search: String, $team: String, $limit: Int, $offset: Int) {
  jobs(search: $search, team: $team, limit: $limit, offset: $offset) {
    totalCount
    items { ` + jobDefFields + ` }
  }
}`

const jobDetailQuery = `query Job($name: String!, $version: Int, $status: String) {
  job(name: $name, version: $version, status: $status) {
    job { ` + jobDefFields + ` }
    version {
      id jobId name mode version status origin gitCommit source compiled contentHash
      declaredSteps createdBy publishedAt publishedBy createdAt
    }
  }
}`

const jobRunsQuery = `query JobRuns($job: String, $threadId: String, $status: String, $limit: Int) {
  jobRuns(job: $job, threadId: $threadId, status: $status, limit: $limit) {
    id kind jobId jobName jobVersion triggerThreadId targetThreadId
    triggerType triggerEventId triggerPayload causationDepth status attemptCount maxAttempts
    error output deadlineAt workerService workerVersion versionMismatch attemptHistory
    startedAt completedAt createdAt
    steps { runId seq stepName idempotencyKey status output context refs error createdAt }
  }
}`

const jobFlowGraphQuery = `query JobFlowGraph($rulebook: String, $includeDrafts: Boolean) {
  jobFlowGraph(rulebook: $rulebook, includeDrafts: $includeDrafts) {
    rulebook includeDrafts
    nodes { id kind label rulebook status version metadata }
    edges { from to kind label rulebook }
    warnings { code severity message nodes }
    summary { rulebooks rules jobs inputs steps }
  }
}`

func (c client) jobsSdk(ctx context.Context) (types, etag string, err error) {
	status, headers, body, err := c.requestRaw(ctx, "GET", "/jobs/sdk", "", nil)
	if err == nil && status >= 200 && status < 300 && strings.TrimSpace(string(body)) != "" {
		return string(body), headers.Get("ETag"), nil
	}
	raw, gErr := c.graphql(ctx, jobsSdkQuery, nil)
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
		} `json:"jobsSdk"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", "", err
	}
	return data.Sdk.Types, data.Sdk.Etag, nil
}

func (c client) jobNames(ctx context.Context) ([]string, error) {
	const page = 200
	var names []string
	for offset := 0; ; offset += page {
		list, err := c.fetchJobsList(ctx, "", "", page, offset)
		if err != nil {
			return nil, err
		}
		for _, it := range list.Items {
			names = append(names, it.Name)
		}
		if len(list.Items) < page || len(names) >= list.TotalCount {
			return names, nil
		}
	}
}

func (c client) fetchJobVersion(ctx context.Context, name string, version int) (jobDetailDTO, error) {
	vars := map[string]any{"name": name}
	if version > 0 {
		vars["version"] = version
	}
	raw, err := c.graphql(ctx, jobDetailQuery, vars)
	if err != nil {
		return jobDetailDTO{}, err
	}
	var data struct {
		Job jobDetailDTO `json:"job"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return jobDetailDTO{}, err
	}
	return data.Job, nil
}

func (c client) fetchJobRuns(ctx context.Context, name, threadID, status string, limit int) ([]jobRunDTO, error) {
	vars := map[string]any{}
	if s := strings.TrimSpace(name); s != "" {
		vars["job"] = s
	}
	if s := strings.TrimSpace(threadID); s != "" {
		vars["threadId"] = s
	}
	if s := strings.TrimSpace(status); s != "" {
		vars["status"] = s
	}
	if limit > 0 {
		vars["limit"] = limit
	}
	raw, err := c.graphql(ctx, jobRunsQuery, vars)
	if err != nil {
		return nil, err
	}
	var data struct {
		Runs []jobRunDTO `json:"jobRuns"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	return data.Runs, nil
}

func (c client) fetchJobFlowGraph(ctx context.Context, rulebook string, includeDrafts bool) (jobFlowGraphDTO, error) {
	vars := map[string]any{"includeDrafts": includeDrafts}
	if strings.TrimSpace(rulebook) != "" {
		vars["rulebook"] = strings.TrimSpace(rulebook)
	}
	raw, err := c.graphql(ctx, jobFlowGraphQuery, vars)
	if err != nil {
		return jobFlowGraphDTO{}, err
	}
	var data struct {
		Graph jobFlowGraphDTO `json:"jobFlowGraph"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return jobFlowGraphDTO{}, err
	}
	return data.Graph, nil
}

func (c client) jobTest(ctx context.Context, payload map[string]any) (jobTestRespDTO, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return jobTestRespDTO{}, err
	}
	raw, err := c.request(ctx, "POST", "/v1/jobs/test", "application/json", body)
	if err != nil {
		return jobTestRespDTO{}, err
	}
	var resp jobTestRespDTO
	if err := json.Unmarshal(raw, &resp); err != nil {
		return jobTestRespDTO{}, err
	}
	return resp, nil
}

func (c client) jobPublish(ctx context.Context, name string, version int) (jobDetailDTO, error) {
	body, err := json.Marshal(map[string]string{"status": "live"})
	if err != nil {
		return jobDetailDTO{}, err
	}
	path := fmt.Sprintf("/v1/jobs/%s/versions/%d/status", url.PathEscape(name), version)
	raw, err := c.request(ctx, "POST", path, "application/json", body)
	if err != nil {
		return jobDetailDTO{}, err
	}
	var resp jobDetailDTO
	if err := json.Unmarshal(raw, &resp); err != nil {
		return jobDetailDTO{}, err
	}
	return resp, nil
}

func (c client) fetchJobsList(ctx context.Context, search, team string, limit, offset int) (jobListDTO, error) {
	vars := map[string]any{}
	if s := strings.TrimSpace(search); s != "" {
		vars["search"] = s
	}
	if s := strings.TrimSpace(team); s != "" {
		vars["team"] = s
	}
	if limit > 0 {
		vars["limit"] = limit
	}
	if offset > 0 {
		vars["offset"] = offset
	}
	raw, err := c.graphql(ctx, jobsListQuery, vars)
	if err != nil {
		return jobListDTO{}, err
	}
	var data struct {
		Jobs jobListDTO `json:"jobs"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return jobListDTO{}, err
	}
	return data.Jobs, nil
}

func (c client) jobRunNow(ctx context.Context, name string, input map[string]any) (jobRunDTO, error) {
	payload := map[string]any{}
	if len(input) > 0 {
		payload["input"] = input
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return jobRunDTO{}, err
	}
	path := fmt.Sprintf("/v1/jobs/%s/run", url.PathEscape(strings.TrimSpace(name)))
	raw, err := c.request(ctx, "POST", path, "application/json", body)
	if err != nil {
		return jobRunDTO{}, err
	}
	var resp struct {
		Run jobRunDTO `json:"run"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return jobRunDTO{}, err
	}
	return resp.Run, nil
}

func (c client) jobSetPausedState(ctx context.Context, name, verb string) (jobDefDTO, error) {
	path := fmt.Sprintf("/v1/jobs/%s/%s", url.PathEscape(strings.TrimSpace(name)), verb)
	raw, err := c.request(ctx, "POST", path, "application/json", []byte("{}"))
	if err != nil {
		return jobDefDTO{}, err
	}
	var resp struct {
		Job jobDefDTO `json:"job"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return jobDefDTO{}, err
	}
	return resp.Job, nil
}
