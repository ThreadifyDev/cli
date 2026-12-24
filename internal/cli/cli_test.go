package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreadifyDev/cli/internal/sdkpb"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

func setup(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("THREADIFY_CLI_CONFIG", filepath.Join(t.TempDir(), "cli.yaml"))
	t.Setenv("THREADIFY_ENGINE_URL", server.URL+"/proxy")
	t.Setenv("THREADIFY_API_KEY", "test-private-key")
	return server.URL
}
func invoke(t *testing.T, input string, args ...string) (string, error) {
	t.Helper()
	var output, stderr bytes.Buffer
	err := Run(context.Background(), args, strings.NewReader(input), &output, &stderr)
	return output.String(), err
}

func TestRulebooksAndProfileWrites(t *testing.T) {
	var method, path, content string
	var data []byte
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "test-private-key", r.Header.Get("X-API-Key"))
		method, path, content = r.Method, r.URL.Path, r.Header.Get("Content-Type")
		data, _ = io.ReadAll(r.Body)
		fmt.Fprint(w, `{"id":"created"}`)
	})
	for _, action := range []string{"create", "update"} {
		args := []string{"rulebooks", action, "--file", "-"}
		if action == "update" {
			args = append(args, "--id", "rulebook-123")
		}
		_, err := invoke(t, "name: example\n", args...)
		require.NoError(t, err)
		require.Equal(t, "application/yaml", content)
		require.Equal(t, "name: example\n", string(data))
		if action == "update" {
			require.Equal(t, "PUT", method)
			require.Equal(t, "/proxy/v1/rulebooks/rulebook-123", path)
		} else {
			require.Equal(t, "POST", method)
		}
	}
	_, err := invoke(t, "", "profiles", "create", "--type-id", "type-1", "--ref-value", "CUST-001", "--name", "Jane Doe")
	require.NoError(t, err)
	require.Equal(t, "PUT", method)
	require.Equal(t, "/proxy/v1/entity-profiles", path)
	require.Equal(t, "application/json", content)
	require.JSONEq(t, `{"type_id":"type-1","ref_value":"CUST-001","name":"Jane Doe"}`, string(data))
}

func TestGraphQLVariablesAndVerificationExit(t *testing.T) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/proxy/graphql", r.URL.Path)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		fmt.Fprint(w, `{"data":{"verifyThreadIntegrity":{"verified":false,"error":"broken"}}}`)
	})
	_, err := invoke(t, "", "threads", "find", "--ref-key", "order_id", "--ref-value", `quote"value`)
	require.NoError(t, err)
	require.Equal(t, `quote"value`, body.Variables["value"])
	require.NotContains(t, body.Query, `quote"value`)
	output, err := invoke(t, "", "threads", "verify", "--id", "123", "--json")
	require.ErrorContains(t, err, "integrity verification failed")
	require.Contains(t, output, `"verified": false`)
}

func TestRequestFailuresAndRedirectProtection(t *testing.T) {
	hits := 0
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer destination.Close()
	response := "redirect"
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch response {
		case "redirect":
			http.Redirect(w, r, destination.URL, 307)
		case "graphql":
			fmt.Fprint(w, `{"errors":[{"message":"test-private-key denied"}]}`)
		case "http":
			http.Error(w, "test-private-key denied", 403)
		default:
			fmt.Fprint(w, "not JSON")
		}
	})
	for _, mode := range []string{"redirect", "graphql", "http", "invalid"} {
		response = mode
		_, err := invoke(t, "", "profiles", "list", "--type", "Customers")
		require.Error(t, err)
		require.NotContains(t, err.Error(), "test-private-key")
	}
	require.Zero(t, hits)
}

func TestConfigPermissionsAndEndpointCredentialIsolation(t *testing.T) {
	server := setup(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":{"entityProfilesByType":{"totalCount":0,"items":[]}}}`)
	})
	t.Setenv("THREADIFY_ENGINE_URL", "")
	t.Setenv("THREADIFY_API_KEY", "")
	output, err := invoke(t, "secret-from-stdin\n", "config", "set", "--engine-url", server+"/proxy/", "--api-key-stdin")
	require.NoError(t, err)
	require.NotContains(t, output, "secret-from-stdin")
	info, err := os.Stat(configPath())
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	_, err = invoke(t, "", "profiles", "list", "--type", "Customers")
	require.NoError(t, err)
	_, err = invoke(t, "", "profiles", "list", "--type", "Customers", "--engine-url", "https://another.example")
	require.ErrorContains(t, err, "API_KEY")
	_, err = invoke(t, "", "config", "set", "--engine-url", "https://another.example")
	require.NoError(t, err)
	cfg, err := readConfig()
	require.NoError(t, err)
	require.Empty(t, cfg.APIKey)
}

func TestSkillInstallCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, "custom-codex"))
	t.Setenv("THREADIFY_CLI_CONFIG", filepath.Join(t.TempDir(), "invalid.yaml"))
	require.NoError(t, os.WriteFile(os.Getenv("THREADIFY_CLI_CONFIG"), []byte("not: [valid"), 0600))

	output, err := invoke(t, "", "skills", "install", "--agent", "codex", "--json")
	require.NoError(t, err, "local skill installation must not load Engine configuration")
	var result skillInstallResult
	require.NoError(t, json.Unmarshal([]byte(output), &result))
	require.Equal(t, "user", result.Scope)
	require.Equal(t, "installed", result.Installations[0].Status)
	require.FileExists(t, filepath.Join(home, "custom-codex", "skills", "cli-guidance", "SKILL.md"))
	require.FileExists(t, filepath.Join(home, "custom-codex", "skills", "rulebook-design", "SKILL.md"))
}

func TestInstallBundledSkillForAllAgents(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex-home"))

	result, err := installBundledSkillAt("all", false, false, home, project)
	require.NoError(t, err)
	require.Len(t, result.Skills, 11)
	require.Len(t, result.Installations, 4*len(result.Skills))
	for _, installation := range result.Installations {
		require.Equal(t, "installed", installation.Status)
		data, readErr := os.ReadFile(filepath.Join(installation.Path, "SKILL.md"))
		require.NoError(t, readErr)
		require.Contains(t, string(data), "name: "+installation.Skill)
	}
	require.FileExists(t, filepath.Join(home, ".claude", "skills", "sdk-guidance", "references", "record-steps.md"))
	require.FileExists(t, filepath.Join(home, ".claude", "skills", "sdk-guidance", "references", "types-python.pyi"))
	require.FileExists(t, filepath.Join(home, ".claude", "skills", "rulebook-design", "references", "wait-for.md"))
	require.FileExists(t, filepath.Join(home, ".claude", "skills", "cli-guidance", "references", "commands.md"))

	result, err = installBundledSkillAt("all", false, false, home, project)
	require.NoError(t, err)
	for _, installation := range result.Installations {
		require.Equal(t, "unchanged", installation.Status)
	}

	claudeSkill := filepath.Join(home, ".claude", "skills", "rulebook-design", "SKILL.md")
	require.NoError(t, os.WriteFile(claudeSkill, []byte("locally edited"), 0644))
	_, err = installBundledSkillAt("claude", false, false, home, project)
	require.ErrorContains(t, err, "--force")
	result, err = installBundledSkillAt("claude", false, true, home, project)
	require.NoError(t, err)
	var replaced bool
	for _, installation := range result.Installations {
		if installation.Skill == "rulebook-design" {
			require.Equal(t, "replaced", installation.Status)
			replaced = true
		} else {
			require.Equal(t, "unchanged", installation.Status)
		}
	}
	require.True(t, replaced)
}

func TestProjectSkillTargetsAndRootDiscovery(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, ".git"), 0755))
	nested := filepath.Join(root, "packages", "service")
	require.NoError(t, os.MkdirAll(nested, 0755))
	require.Equal(t, root, findProjectRoot(nested))

	expected := map[string]string{
		"claude":  filepath.Join(root, ".claude", "skills", "cli-guidance"),
		"codex":   filepath.Join(root, ".agents", "skills", "cli-guidance"),
		"copilot": filepath.Join(root, ".github", "skills", "cli-guidance"),
		"cursor":  filepath.Join(root, ".cursor", "skills", "cli-guidance"),
	}
	for agent, target := range expected {
		result, err := installBundledSkillAt(agent, true, false, t.TempDir(), root)
		require.NoError(t, err, agent)
		require.Equal(t, target, result.Installations[0].Path)
		require.FileExists(t, filepath.Join(target, "SKILL.md"))
	}
}

func TestBadArgumentsMakeNoRequests(t *testing.T) {
	hits := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) { hits++ })
	for _, args := range [][]string{
		{"rulebooks", "delete", "--id", "123"}, {"rulebooks", "create"}, {"rulebooks", "list", "--refs", "{}"}, {"threads", "find"}, {"threads", "start", "--refs", "null"}, {"threads", "start", "--tags", "null"}, {"profiles", "get"}, {"profiles", "list", "--type", "Customer", "--limit", "0"}, {"rulebooks", "list", "--engine-url", "https://host/path?key=secret"}, {"threads", "get", "--id", "123", "--timeout", "0s"}, {"skills", "install"}, {"skills", "install", "--agent", "chatgpt"}, {"skills", "install", "--agent", "codex", "--project", "--user"}, {"profile-types", "list"}, {"profile-types", "create", "--file", "-"}, {"unknown", "list"},
	} {
		_, err := invoke(t, "", args...)
		require.Error(t, err, args)
	}
	require.Zero(t, hits)
}

type recordedGRPCCall struct {
	Method    string
	SessionID string
	Req       proto.Message
}

type fakeGRPCEngine struct {
	mu       sync.Mutex
	calls    []recordedGRPCCall
	rawPaths []string
	sessions map[string]bool
	seq      atomic.Int64
	apiKey   string

	onConnect         func(ctx context.Context, req *sdkpb.ConnectRequest) (*sdkpb.OperationResponse, error)
	onStartThread     func(ctx context.Context, req *sdkpb.StartThreadRequest, sessionID string) (*sdkpb.OperationResponse, error)
	onAddRefs         func(ctx context.Context, req *sdkpb.AddRefsRequest, sessionID string) (*sdkpb.OperationResponse, error)
	onCloseThread     func(ctx context.Context, req *sdkpb.CloseThreadRequest, sessionID string) (*sdkpb.OperationResponse, error)
	onCloseConnection func(ctx context.Context, req *sdkpb.EmptyRequest, sessionID string) (*sdkpb.OperationResponse, error)
}

func newFakeGRPCEngine() *fakeGRPCEngine {
	return &fakeGRPCEngine{
		apiKey:   "test-private-key",
		sessions: make(map[string]bool),
	}
}

func incomingSession(ctx context.Context) string {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ""
	}
	vals := md.Get(sessionMetadataKey)
	if len(vals) == 0 {
		return ""
	}
	return vals[0]
}

func mustStruct(t *testing.T, m map[string]any) *structpb.Struct {
	t.Helper()
	s, err := structpb.NewStruct(m)
	require.NoError(t, err)
	return s
}

func (e *fakeGRPCEngine) recordCall(method, sid string, req proto.Message) {
	e.mu.Lock()
	e.calls = append(e.calls, recordedGRPCCall{
		Method:    method,
		SessionID: sid,
		Req:       proto.Clone(req),
	})
	e.mu.Unlock()
}

func (e *fakeGRPCEngine) recordRawPath(p string) {
	e.mu.Lock()
	e.rawPaths = append(e.rawPaths, p)
	e.mu.Unlock()
}

func (e *fakeGRPCEngine) snapshotRawPaths() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, len(e.rawPaths))
	copy(out, e.rawPaths)
	return out
}

func (e *fakeGRPCEngine) countMethod(method string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, c := range e.calls {
		if c.Method == method {
			n++
		}
	}
	return n
}

func (e *fakeGRPCEngine) activeSessions() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.sessions)
}

func (e *fakeGRPCEngine) validateSession(ctx context.Context) (string, error) {
	sid := incomingSession(ctx)
	e.mu.Lock()
	ok := sid != "" && e.sessions[sid]
	e.mu.Unlock()
	if !ok {
		return sid, status.Error(codes.Unauthenticated, "RPC session missing or expired")
	}
	return sid, nil
}

func (e *fakeGRPCEngine) grpcServer() *grpc.Server {
	srv := grpc.NewServer()
	desc := grpc.ServiceDesc{
		ServiceName: grpcService,
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{
			{
				MethodName: "Connect",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					req := &sdkpb.ConnectRequest{}
					if err := dec(req); err != nil {
						return nil, err
					}
					e.recordCall("Connect", "", req)
					if e.onConnect != nil {
						return e.onConnect(ctx, req)
					}
					if req.GetApiKey() != e.apiKey {
						return &sdkpb.OperationResponse{Status: "error", Message: "invalid api key: " + req.GetApiKey()}, nil
					}
					sid := fmt.Sprintf("sess-%d", e.seq.Add(1))
					e.mu.Lock()
					e.sessions[sid] = true
					e.mu.Unlock()
					return &sdkpb.OperationResponse{Status: "success", SessionId: sid}, nil
				},
			},
			{
				MethodName: "StartThread",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					req := &sdkpb.StartThreadRequest{}
					if err := dec(req); err != nil {
						return nil, err
					}
					sid, err := e.validateSession(ctx)
					e.recordCall("StartThread", sid, req)
					if err != nil {
						return nil, err
					}
					if e.onStartThread != nil {
						return e.onStartThread(ctx, req, sid)
					}
					return &sdkpb.OperationResponse{Status: "success"}, nil
				},
			},
			{
				MethodName: "AddRefs",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					req := &sdkpb.AddRefsRequest{}
					if err := dec(req); err != nil {
						return nil, err
					}
					sid, err := e.validateSession(ctx)
					e.recordCall("AddRefs", sid, req)
					if err != nil {
						return nil, err
					}
					if e.onAddRefs != nil {
						return e.onAddRefs(ctx, req, sid)
					}
					return &sdkpb.OperationResponse{Status: "success"}, nil
				},
			},
			{
				MethodName: "CloseThread",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					req := &sdkpb.CloseThreadRequest{}
					if err := dec(req); err != nil {
						return nil, err
					}
					sid, err := e.validateSession(ctx)
					e.recordCall("CloseThread", sid, req)
					if err != nil {
						return nil, err
					}
					if e.onCloseThread != nil {
						return e.onCloseThread(ctx, req, sid)
					}
					return &sdkpb.OperationResponse{Status: "success"}, nil
				},
			},
			{
				MethodName: "CloseConnection",
				Handler: func(_ any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
					req := &sdkpb.EmptyRequest{}
					if err := dec(req); err != nil {
						return nil, err
					}
					sid := incomingSession(ctx)
					e.recordCall("CloseConnection", sid, req)
					e.mu.Lock()
					delete(e.sessions, sid)
					e.mu.Unlock()
					if e.onCloseConnection != nil {
						return e.onCloseConnection(ctx, req, sid)
					}
					return &sdkpb.OperationResponse{Status: "success"}, nil
				},
			},
		},
	}
	srv.RegisterService(&desc, e)
	return srv
}

func setupGRPC(t *testing.T, eng *fakeGRPCEngine, restHandler http.HandlerFunc) string {
	t.Helper()
	gs := eng.grpcServer()
	strippedGRPC := http.StripPrefix("/proxy", gs)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/proxy/"+grpcService+"/") {
			eng.recordRawPath(r.URL.Path)
			strippedGRPC.ServeHTTP(w, r)
			return
		}
		if restHandler != nil {
			restHandler(w, r)
			return
		}
		http.NotFound(w, r)
	})
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	httpSrv := &http.Server{
		Handler:   handler,
		Protocols: protocols,
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
		gs.Stop()
		_ = ln.Close()
	})
	baseURL := "http://" + ln.Addr().String()
	t.Setenv("THREADIFY_CLI_CONFIG", filepath.Join(t.TempDir(), "cli.yaml"))
	t.Setenv("THREADIFY_ENGINE_URL", baseURL+"/proxy")
	t.Setenv("THREADIFY_API_KEY", "test-private-key")
	return baseURL
}

func TestParseGRPCTarget(t *testing.T) {
	target, prefix, creds, err := parseGRPCTarget("http://engine.local/proxy/")
	require.NoError(t, err)
	require.Equal(t, "dns:///engine.local:80", target)
	require.Equal(t, "/proxy", prefix)
	require.Equal(t, "insecure", creds.Info().SecurityProtocol)

	target, prefix, creds, err = parseGRPCTarget("https://engine.local")
	require.NoError(t, err)
	require.Equal(t, "dns:///engine.local:443", target)
	require.Equal(t, "", prefix)
	require.Equal(t, "tls", creds.Info().SecurityProtocol)

	target, prefix, _, err = parseGRPCTarget("http://127.0.0.1:8080/v1/proxy")
	require.NoError(t, err)
	require.Equal(t, "dns:///127.0.0.1:8080", target)
	require.Equal(t, "/v1/proxy", prefix)

	for _, bad := range []string{
		"ftp://engine.local",
		"http://user:pass@engine.local",
		"http://engine.local?key=1",
		"http://engine.local#frag",
		"http://engine.local:",
		"http://engine.local:99999",
		"http://",
	} {
		_, _, _, err = parseGRPCTarget(bad)
		require.Error(t, err, bad)
	}
}

func TestGRPCAuthenticationAndThreadOperations(t *testing.T) {
	eng := newFakeGRPCEngine()
	eng.onStartThread = func(ctx context.Context, req *sdkpb.StartThreadRequest, sid string) (*sdkpb.OperationResponse, error) {
		require.Equal(t, "ORD-1001", req.GetRefs()["order_id"])
		require.Empty(t, req.GetThreadKey())
		return &sdkpb.OperationResponse{
			Status: "success",
			Data:   mustStruct(t, map[string]any{"action": "startThread", "status": "success", "threadId": "123"}),
		}, nil
	}
	eng.onAddRefs = func(ctx context.Context, req *sdkpb.AddRefsRequest, sid string) (*sdkpb.OperationResponse, error) {
		require.Equal(t, "123", req.GetThreadId())
		require.Equal(t, "C-7", req.GetRefs()["customer_id"])
		return &sdkpb.OperationResponse{
			Status: "success",
			Data:   mustStruct(t, map[string]any{"action": "addRefs", "status": "success", "threadId": "123", "message": "References added"}),
		}, nil
	}
	setupGRPC(t, eng, nil)

	output, err := invoke(t, "", "threads", "start", "--refs", `{"order_id":"ORD-1001"}`, "--json")
	require.NoError(t, err)
	require.Contains(t, output, `"threadId": "123"`)
	require.Equal(t, []string{
		"/proxy/threadify.v1.ThreadifyService/Connect",
		"/proxy/threadify.v1.ThreadifyService/StartThread",
		"/proxy/threadify.v1.ThreadifyService/CloseConnection",
	}, eng.snapshotRawPaths())
	require.Zero(t, eng.activeSessions())

	output, err = invoke(t, "", "threads", "add-refs", "--id", "123", "--refs", `{"customer_id":"C-7"}`, "--json")
	require.NoError(t, err)
	require.Contains(t, output, `"threadId": "123"`)
	require.Contains(t, output, `"message": "References added"`)
	require.Equal(t, 1, eng.countMethod("AddRefs"))
	require.Equal(t, 2, eng.countMethod("CloseConnection"))
	require.Zero(t, eng.activeSessions())
}

func TestGRPCTimeoutAndFailure(t *testing.T) {
	t.Run("connect_error", func(t *testing.T) {
		eng := newFakeGRPCEngine()
		eng.onConnect = func(ctx context.Context, req *sdkpb.ConnectRequest) (*sdkpb.OperationResponse, error) {
			return &sdkpb.OperationResponse{Status: "error", Message: "test-private-key denied"}, nil
		}
		setupGRPC(t, eng, nil)
		_, err := invoke(t, "", "threads", "start", "--timeout", "1s")
		require.Error(t, err)
		require.Contains(t, err.Error(), "[redacted] denied")
		require.NotContains(t, err.Error(), "test-private-key")
		require.Zero(t, eng.countMethod("StartThread"))
	})

	t.Run("connect_grpc_error", func(t *testing.T) {
		eng := newFakeGRPCEngine()
		eng.onConnect = func(ctx context.Context, req *sdkpb.ConnectRequest) (*sdkpb.OperationResponse, error) {
			return nil, status.Error(codes.Unauthenticated, "test-private-key rejected")
		}
		setupGRPC(t, eng, nil)
		_, err := invoke(t, "", "threads", "start", "--timeout", "1s")
		require.Error(t, err)
		require.NotContains(t, err.Error(), "test-private-key")
		require.Zero(t, eng.countMethod("StartThread"))
	})

	t.Run("empty_session", func(t *testing.T) {
		eng := newFakeGRPCEngine()
		eng.onConnect = func(ctx context.Context, req *sdkpb.ConnectRequest) (*sdkpb.OperationResponse, error) {
			return &sdkpb.OperationResponse{Status: "success"}, nil
		}
		setupGRPC(t, eng, nil)
		_, err := invoke(t, "", "threads", "start", "--timeout", "1s")
		require.ErrorContains(t, err, "empty session ID")
		require.Zero(t, eng.countMethod("StartThread"))
	})

	t.Run("operation_error", func(t *testing.T) {
		eng := newFakeGRPCEngine()
		eng.onStartThread = func(ctx context.Context, req *sdkpb.StartThreadRequest, sid string) (*sdkpb.OperationResponse, error) {
			return &sdkpb.OperationResponse{Status: "error", Message: "test-private-key forbidden"}, nil
		}
		setupGRPC(t, eng, nil)
		_, err := invoke(t, "", "threads", "start", "--timeout", "1s")
		require.Error(t, err)
		require.Contains(t, err.Error(), "[redacted] forbidden")
		require.NotContains(t, err.Error(), "test-private-key")
		require.Equal(t, 1, eng.countMethod("CloseConnection"))
		require.Zero(t, eng.activeSessions())
	})

	t.Run("timeout", func(t *testing.T) {
		eng := newFakeGRPCEngine()
		eng.onStartThread = func(ctx context.Context, req *sdkpb.StartThreadRequest, sid string) (*sdkpb.OperationResponse, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(500 * time.Millisecond):
				return &sdkpb.OperationResponse{Status: "success"}, nil
			}
		}
		setupGRPC(t, eng, nil)
		_, err := invoke(t, "", "threads", "start", "--timeout", "50ms")
		require.Error(t, err)
		require.Equal(t, 1, eng.countMethod("StartThread"))
	})
}

func TestBrowserLoginAndLogout(t *testing.T) {
	pollCount := 0
	revoked := 0
	var hash string
	server := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/proxy/auth/cli/start":
			require.Empty(t, r.Header.Get("X-API-Key"))
			var body map[string]string
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			hash = body["credential_hash"]
			require.Len(t, hash, 64)
			json.NewEncoder(w).Encode(map[string]any{"transaction_id": "transaction", "poll_token": "poll", "verification_url": "https://ui.example/login#browser-token", "expires_at": time.Now().Add(time.Minute)})
		case "/proxy/auth/cli/poll":
			require.Empty(t, r.Header.Get("X-API-Key"))
			pollCount++
			json.NewEncoder(w).Encode(map[string]any{"status": "authenticated", "credential_id": "credential", "expires_at": time.Now().Add(time.Hour)})
		case "/proxy/auth/cli/revoke":
			require.True(t, strings.HasPrefix(r.Header.Get("X-API-Key"), "tfcli_"))
			revoked++
			fmt.Fprint(w, `{"revoked":true}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	output, err := invoke(t, "", "--api-url", server+"/proxy", "login", "--no-browser")
	require.NoError(t, err)
	require.Contains(t, output, "Signed in")
	require.Equal(t, 1, pollCount)
	cfg, err := readConfig()
	require.NoError(t, err)
	require.Equal(t, "credential", cfg.CredentialID)
	require.NotContains(t, output, cfg.APIKey)
	// Logout ignores an unrelated ambient URL/key and revokes the saved login.
	t.Setenv("THREADIFY_API_URL", "https://unrelated.example")
	_, err = invoke(t, "", "logout")
	require.NoError(t, err)
	require.Equal(t, 1, revoked)
	cfg, err = readConfig()
	require.NoError(t, err)
	require.Empty(t, cfg.APIKey)
	require.Equal(t, server+"/proxy", cfg.EngineURL)
}

func TestKeyedThreadCreateAndResume(t *testing.T) {
	var calls atomic.Int32
	eng := newFakeGRPCEngine()
	eng.onStartThread = func(ctx context.Context, req *sdkpb.StartThreadRequest, sid string) (*sdkpb.OperationResponse, error) {
		require.Equal(t, "order:123", req.GetThreadKey())
		if calls.Add(1) == 1 {
			require.Equal(t, "checkout:1", req.GetRulebookName())
			require.Equal(t, "Order", req.GetLabel())
			require.Empty(t, req.GetRole())
			require.Empty(t, req.GetRefs())
			require.Empty(t, req.GetTags())
		} else {
			require.Empty(t, req.GetRulebookName())
			require.Empty(t, req.GetLabel())
			require.Empty(t, req.GetRole())
			require.Empty(t, req.GetRefs())
			require.Empty(t, req.GetTags())
		}
		return &sdkpb.OperationResponse{
			Status: "success",
			Data: mustStruct(t, map[string]any{
				"action":          "startThread",
				"status":          "success",
				"threadId":        "internal",
				"threadKey":       "order:123",
				"rulebookName":    "checkout",
				"rulebookVersion": 1,
			}),
		}, nil
	}
	setupGRPC(t, eng, nil)

	output, err := invoke(t, "", "threads", "resolve", "--thread-key", " order:123 ", "--rulebook", "checkout:1", "--label", "Order", "--json")
	require.NoError(t, err)
	require.Contains(t, output, `"threadId": "internal"`)
	output, err = invoke(t, "", "threads", "resolve", "--thread-key", "order:123", "--json")
	require.NoError(t, err)
	require.Contains(t, output, `"rulebookVersion": 1`)
	require.Equal(t, int32(2), calls.Load())
	require.Zero(t, eng.activeSessions())
}

func TestInvalidThreadKeysMakeNoRequests(t *testing.T) {
	hits := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) { hits++ })
	for _, key := range []string{"", " ", strings.Repeat("é", 513)} {
		_, err := invoke(t, "", "threads", "resolve", "--thread-key", key)
		require.ErrorContains(t, err, "--thread-key")
	}
	require.Zero(t, hits)
}

func invokeWithStderr(t *testing.T, input string, args ...string) (string, string, error) {
	t.Helper()
	var output, stderr bytes.Buffer
	err := Run(context.Background(), args, strings.NewReader(input), &output, &stderr)
	return output.String(), stderr.String(), err
}

func TestThreadsDeleteValidationMakesNoRequests(t *testing.T) {
	hits := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) { hits++ })
	for _, args := range [][]string{
		{"threads", "delete"},
		{"threads", "delete", "--dry-run"},
		{"threads", "delete", "--id", "t1", "--status", "completed"},
		{"threads", "delete", "--id", "t1", "--all"},
		{"threads", "delete", "--version", "2"},
		{"threads", "delete", "--ref", "missing-equals"},
		{"threads", "delete", "--ref", "=value"},
		{"threads", "delete", "--ref", "   =value"},
		{"threads", "delete", "--status", "completed", "extra-arg"},
	} {
		_, err := invoke(t, "", args...)
		require.Error(t, err, args)
	}
	require.Zero(t, hits)
}

func TestThreadsDeleteDryRunAndFilterMapping(t *testing.T) {
	var seen []map[string]any
	server := setup(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "POST", r.Method)
		require.Equal(t, "/proxy/v1/threads/delete", r.URL.Path)
		require.Equal(t, "flag-key", r.Header.Get("X-API-Key"))
		var payload map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
		seen = append(seen, payload)
		json.NewEncoder(w).Encode(deleteThreadsResponse{
			Matched:        5,
			SkippedRunning: 2,
			Remaining:      3,
		})
	})

	output, err := invoke(t, "",
		"--api-url", server+"/proxy", "--key", "flag-key", "--timeout", "10s",
		"threads", "delete",
		"--rulebook", "orders",
		"--version", "3",
		"--status", "failed",
		"--tag", "vip", "--tag", "eu",
		"--ref", "order_id=ORD-1", "--ref", "region=us=east",
		"--ref-key", "customer_id",
		"--ref-value", "C-9",
		"--before", "2026-01-02T00:00:00Z",
		"--after", "2026-01-01T00:00:00Z",
		"--completed-before", "2026-01-03T00:00:00Z",
		"--completed-after", "2026-01-02T12:00:00Z",
		"--team", "payments",
		"--dry-run",
	)
	require.NoError(t, err)
	require.Len(t, seen, 1)
	require.Equal(t, true, seen[0]["dryRun"])
	require.Equal(t, false, seen[0]["includeRunning"])
	filter := seen[0]["filter"].(map[string]any)
	require.Equal(t, "orders", filter["rulebookName"])
	require.EqualValues(t, 3, filter["rulebookVersion"])
	require.Equal(t, "failed", filter["status"])
	require.Equal(t, []any{"vip", "eu"}, filter["tags"])
	require.Equal(t, map[string]any{"order_id": "ORD-1", "region": "us=east"}, filter["refs"])
	require.Equal(t, "customer_id", filter["refKey"])
	require.Equal(t, "C-9", filter["refValue"])
	require.Equal(t, "2026-01-02T00:00:00Z", filter["startedBefore"])
	require.Equal(t, "2026-01-01T00:00:00Z", filter["startedAfter"])
	require.Equal(t, "2026-01-03T00:00:00Z", filter["completedBefore"])
	require.Equal(t, "2026-01-02T12:00:00Z", filter["completedAfter"])
	require.Equal(t, "payments", filter["team"])

	var resp deleteThreadsResponse
	require.NoError(t, json.Unmarshal([]byte(output), &resp))
	require.Equal(t, deleteThreadsResponse{Matched: 5, SkippedRunning: 2, Remaining: 3}, resp)
}

func TestThreadsDeleteConfirmationAndAllTypedPrompt(t *testing.T) {
	t.Run("declined prompt cancels without deleting", func(t *testing.T) {
		for _, input := range []string{"", "n\n", "no\n"} {
			calls := 0
			setup(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				var req deleteThreadsPayload
				require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				require.True(t, req.DryRun)
				json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 2, Remaining: 2})
			})
			_, stderr, err := invokeWithStderr(t, input, "threads", "delete", "--id", "t1", "--id", "t2")
			require.ErrorContains(t, err, "cancelled")
			require.Contains(t, stderr, "Matched 2 thread(s); 2 eligible to delete.")
			require.Equal(t, 1, calls)
		}
	})

	t.Run("confirmed with y deletes", func(t *testing.T) {
		var dryRuns []bool
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			var req deleteThreadsPayload
			require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			dryRuns = append(dryRuns, req.DryRun)
			if req.DryRun {
				json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 2, SkippedRunning: 1, Remaining: 1})
				return
			}
			json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 2, Deleted: 1, SkippedRunning: 1, Remaining: 0})
		})
		output, stderr, err := invokeWithStderr(t, "y\n", "threads", "delete", "--id", "t1", "--id", "t2")
		require.NoError(t, err)
		require.Equal(t, []bool{true, false}, dryRuns)
		require.Contains(t, stderr, "Skipped 1 running thread(s)")
		var resp deleteThreadsResponse
		require.NoError(t, json.Unmarshal([]byte(output), &resp))
		require.Equal(t, 1, resp.Deleted)
	})

	t.Run("all without filters rejects y and accepts delete or count", func(t *testing.T) {
		calls := 0
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			var payload map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
			require.Equal(t, map[string]any{}, payload["filter"])
			if payload["dryRun"] == true {
				json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 4, Remaining: 4})
				return
			}
			json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 4, Deleted: 4, Remaining: 0})
		})

		_, _, err := invokeWithStderr(t, "y\n", "threads", "delete", "--all")
		require.ErrorContains(t, err, "cancelled")
		require.Equal(t, 1, calls)

		calls = 0
		output, stderr, err := invokeWithStderr(t, "delete\n", "threads", "delete", "--all")
		require.NoError(t, err)
		require.Contains(t, stderr, `Type "delete" or 4`)
		require.Equal(t, 2, calls)
		require.Contains(t, output, `"deleted": 4`)

		calls = 0
		output, _, err = invokeWithStderr(t, "4", "threads", "delete", "--all")
		require.NoError(t, err)
		require.Equal(t, 2, calls)
		require.Contains(t, output, `"deleted": 4`)
	})

	t.Run("remaining zero skips confirmation and execution", func(t *testing.T) {
		calls := 0
		setup(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 1, SkippedRunning: 1, Remaining: 0})
		})
		output, stderr, err := invokeWithStderr(t, "", "threads", "delete", "--status", "active")
		require.NoError(t, err)
		require.Empty(t, stderr)
		require.Equal(t, 1, calls)
		require.Contains(t, output, `"skippedRunning": 1`)
	})
}

func TestThreadsDeleteBatchLoopAndIncludeRunning(t *testing.T) {
	call := 0
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		var req deleteThreadsPayload
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		require.True(t, req.IncludeRunning)
		call++
		switch call {
		case 1:
			require.True(t, req.DryRun)
			json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 150, Remaining: 150})
		case 2:
			require.False(t, req.DryRun)
			json.NewEncoder(w).Encode(deleteThreadsResponse{
				Matched:        150,
				Deleted:        100,
				DeletedRunning: 12,
				SkippedRunning: 0,
				Remaining:      50,
			})
		case 3:
			require.False(t, req.DryRun)
			json.NewEncoder(w).Encode(deleteThreadsResponse{
				Matched:        50,
				Deleted:        50,
				DeletedRunning: 5,
				SkippedRunning: 1,
				Remaining:      0,
			})
		default:
			t.Fatalf("unexpected call %d", call)
		}
	})

	output, stderr, err := invokeWithStderr(t, "", "threads", "delete", "--status", "active", "--include-running", "--yes")
	require.NoError(t, err)
	require.Empty(t, stderr)
	require.Equal(t, 3, call)
	var summary deleteThreadsResponse
	require.NoError(t, json.Unmarshal([]byte(output), &summary))
	require.Equal(t, deleteThreadsResponse{
		Matched:        150,
		Deleted:        150,
		DeletedRunning: 17,
		SkippedRunning: 1,
		Remaining:      0,
	}, summary)

	// Verify --include-running without --yes warns with the exact running count.
	call = 0
	setup(t, func(w http.ResponseWriter, r *http.Request) {
		call++
		json.NewEncoder(w).Encode(deleteThreadsResponse{Matched: 3, Running: 2, Remaining: 3})
	})
	_, stderr, err = invokeWithStderr(t, "n\n", "threads", "delete", "--id", "t1", "--include-running")
	require.ErrorContains(t, err, "cancelled")
	require.Contains(t, stderr, "Warning: 2 running thread(s) will be cancelled first.")
	require.Equal(t, 1, call)
}

func TestThreadsCloseRESTAnd403GRPCFallback(t *testing.T) {
	t.Run("REST 200 with reason and default status", func(t *testing.T) {
		var method, path string
		var body map[string]any
		eng := newFakeGRPCEngine()
		setupGRPC(t, eng, func(w http.ResponseWriter, r *http.Request) {
			method, path = r.Method, r.URL.EscapedPath()
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			json.NewEncoder(w).Encode(map[string]any{"threadId": "thr/1", "status": body["status"]})
		})
		output, err := invoke(t, "", "threads", "close", "--id", "thr/1", "--reason", "stuck job", "--json")
		require.NoError(t, err)
		require.Equal(t, "POST", method)
		require.Equal(t, "/proxy/v1/threads/thr%2F1/end", path)
		require.Equal(t, "cancelled", body["status"])
		require.Equal(t, "stuck job", body["reason"])
		require.Contains(t, output, `"status": "cancelled"`)
		require.Zero(t, eng.countMethod("CloseThread"))
	})

	t.Run("HTTP 403 falls back to gRPC CloseThread", func(t *testing.T) {
		var restCalls atomic.Int32
		eng := newFakeGRPCEngine()
		eng.onCloseThread = func(ctx context.Context, req *sdkpb.CloseThreadRequest, sid string) (*sdkpb.OperationResponse, error) {
			require.Equal(t, "thr-2", req.GetThreadId())
			require.Equal(t, "completed", req.GetStatus())
			require.Equal(t, "done", req.GetReason())
			return &sdkpb.OperationResponse{
				Status: "success",
				Data: mustStruct(t, map[string]any{
					"action":   "threadEnd",
					"status":   "success",
					"threadId": "thr-2",
				}),
			}, nil
		}
		setupGRPC(t, eng, func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "/proxy/v1/threads/thr-2/end", r.URL.Path)
			restCalls.Add(1)
			http.Error(w, "missing thread.end permission", http.StatusForbidden)
		})
		output, err := invoke(t, "", "threads", "close", "--id", "thr-2", "--status", "completed", "--reason", "done", "--json")
		require.NoError(t, err)
		require.Equal(t, int32(1), restCalls.Load())
		require.Equal(t, 1, eng.countMethod("CloseThread"))
		require.Equal(t, 1, eng.countMethod("CloseConnection"))
		require.Zero(t, eng.activeSessions())
		require.Contains(t, output, `"threadId": "thr-2"`)
	})

	t.Run("non-403 error does not fall back to gRPC", func(t *testing.T) {
		eng := newFakeGRPCEngine()
		setupGRPC(t, eng, func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "not found", http.StatusNotFound)
		})
		_, err := invoke(t, "", "threads", "close", "--id", "thr-404")
		require.ErrorContains(t, err, "Engine HTTP 404")
		require.Zero(t, eng.countMethod("Connect"))
		require.Zero(t, eng.countMethod("CloseThread"))
	})
}

func TestThreadsAttachRulebookREST(t *testing.T) {
	t.Run("REST 200 attaches rulebook with reason", func(t *testing.T) {
		var method, path string
		var body map[string]any
		eng := newFakeGRPCEngine()
		setupGRPC(t, eng, func(w http.ResponseWriter, r *http.Request) {
			method, path = r.Method, r.URL.EscapedPath()
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			json.NewEncoder(w).Encode(map[string]any{
				"threadId":        "thr-1",
				"rulebookName":    "eu-gdpr",
				"rulebookVersion": 2,
				"message":         "Attached rulebook eu-gdpr@2",
			})
		})
		output, err := invoke(t, "", "threads", "attach-rulebook", "--id", "thr-1", "--rulebook", "eu-gdpr:2", "--reason", "Region DE")
		require.NoError(t, err)
		require.Equal(t, "POST", method)
		require.Equal(t, "/proxy/v1/threads/thr-1/rulebooks", path)
		require.Equal(t, "eu-gdpr:2", body["rulebook"])
		require.Equal(t, "Region DE", body["reason"])
		require.Contains(t, output, "Attached rulebook eu-gdpr@2 on thread thr-1")
		require.Zero(t, eng.countMethod("Connect"))
	})

	t.Run("HTTP 403 returns error directly without gRPC fallback", func(t *testing.T) {
		eng := newFakeGRPCEngine()
		setupGRPC(t, eng, func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "/proxy/v1/threads/thr-2/rulebooks", r.URL.Path)
			http.Error(w, "missing thread.write permission", http.StatusForbidden)
		})
		_, err := invoke(t, "", "threads", "attach-rulebook", "--id", "thr-2", "--rulebook", "eu-gdpr", "--reason", "EEA billing")
		require.ErrorContains(t, err, "Engine HTTP 403")
		require.Zero(t, eng.countMethod("Connect"))
	})
}
