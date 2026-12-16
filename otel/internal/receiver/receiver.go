package receiver

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ThreadifyDev/cli/otel/internal/forwarder"
	"github.com/ThreadifyDev/cli/otel/internal/mapper"
	"github.com/ThreadifyDev/cli/otel/internal/policy"
	"github.com/ThreadifyDev/cli/otel/internal/tally"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

const (
	MaxHTTPBodyBytes         = 64 << 20 // 64 MiB
	MaxSpansPerReq           = 10000
	ThreadKeyHeaderName      = "X-Threadify-Thread-Key"
	grpcThreadKeyMetadataKey = "x-threadify-thread-key"
)

// Forwarder abstracts step delivery for unit testing.
type Forwarder interface {
	RecordDropped(count int)
	ForwardBatch(ctx context.Context, steps []mapper.MappedStep) error
	Stats() forwarder.Stats
}

// Server exposes OTLP/HTTP, OTLP/gRPC, and the loopback admin API.
type Server struct {
	coltracepb.UnimplementedTraceServiceServer

	mapper    *mapper.Mapper
	tally     *tally.Store
	forwarder Forwarder
	startedAt time.Time
	version   string
}

// NewServer constructs a receiver Server.
func NewServer(m *mapper.Mapper, t *tally.Store, f Forwarder, version string) *Server {
	return &Server{
		mapper:    m,
		tally:     t,
		forwarder: f,
		startedAt: time.Now().UTC(),
		version:   version,
	}
}

// HTTPHandler returns the OTLP/HTTP handler serving POST /v1/traces.
func (s *Server) HTTPHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/traces", s.handleOTLPHTTP)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}

// AdminHandler returns the loopback-only admin handler serving GET /status and GET /operations.
func (s *Server) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/status", s.handleAdminStatus)
	mux.HandleFunc("/operations", s.handleAdminOperations)
	return mux
}

// Export implements coltracepb.TraceServiceServer for OTLP/gRPC intake.
func (s *Server) Export(ctx context.Context, req *coltracepb.ExportTraceServiceRequest) (*coltracepb.ExportTraceServiceResponse, error) {
	if countSpans(req) > MaxSpansPerReq {
		return nil, fmt.Errorf("request exceeds max %d spans", MaxSpansPerReq)
	}
	res := s.mapper.MapRequestWithOptions(req, s.grpcRequestOptions(ctx))
	s.forwarder.RecordDropped(res.DroppedSpans)
	return s.forwardSteps(ctx, res.Steps), nil
}

// RegisterGRPC attaches the OTLP TraceService to a gRPC server.
func (s *Server) RegisterGRPC(srv *grpc.Server) {
	coltracepb.RegisterTraceServiceServer(srv, s)
}

func (s *Server) handleOTLPHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ct := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
	if ct != "" && ct != "application/x-protobuf" {
		http.Error(w, "unsupported content type; expected application/x-protobuf", http.StatusUnsupportedMediaType)
		return
	}

	body, errStatus, errMsg := readOTLPHTTPBody(r)
	if errStatus != 0 {
		http.Error(w, errMsg, errStatus)
		return
	}

	var req coltracepb.ExportTraceServiceRequest
	if err := proto.Unmarshal(body, &req); err != nil {
		http.Error(w, "invalid OTLP protobuf payload", http.StatusBadRequest)
		return
	}
	if countSpans(&req) > MaxSpansPerReq {
		http.Error(w, fmt.Sprintf("request exceeds max %d spans", MaxSpansPerReq), http.StatusRequestEntityTooLarge)
		return
	}

	res := s.mapper.MapRequestWithOptions(&req, s.httpRequestOptions(r))
	s.forwarder.RecordDropped(res.DroppedSpans)
	w.Header().Set("X-Threadify-Filtered-Spans", strconv.Itoa(res.DroppedSpans))

	resp := s.forwardSteps(r.Context(), res.Steps)
	out, err := proto.Marshal(resp)
	if err != nil {
		http.Error(w, "failed to encode OTLP response", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

func (s *Server) httpRequestOptions(r *http.Request) mapper.RequestOptions {
	if !s.mapper.UseThreadKeyHeader() {
		return mapper.RequestOptions{}
	}
	return mapper.RequestOptions{HeaderThreadKey: r.Header.Get(ThreadKeyHeaderName)}
}

func (s *Server) grpcRequestOptions(ctx context.Context) mapper.RequestOptions {
	if !s.mapper.UseThreadKeyHeader() {
		return mapper.RequestOptions{}
	}
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return mapper.RequestOptions{}
	}
	for _, v := range md.Get(grpcThreadKeyMetadataKey) {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return mapper.RequestOptions{HeaderThreadKey: trimmed}
		}
	}
	return mapper.RequestOptions{}
}

func readOTLPHTTPBody(r *http.Request) ([]byte, int, string) {
	var reader io.Reader = io.LimitReader(r.Body, MaxHTTPBodyBytes+1)
	if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(reader)
		if err != nil {
			return nil, http.StatusBadRequest, "invalid gzip body"
		}
		defer gz.Close()
		reader = io.LimitReader(gz, MaxHTTPBodyBytes+1)
	}

	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, http.StatusBadRequest, "failed to read request body"
	}
	if len(body) > MaxHTTPBodyBytes {
		return nil, http.StatusRequestEntityTooLarge, "request body too large"
	}
	return body, 0, ""
}

func (s *Server) forwardSteps(ctx context.Context, steps []mapper.MappedStep) *coltracepb.ExportTraceServiceResponse {
	resp := &coltracepb.ExportTraceServiceResponse{}
	if len(steps) == 0 {
		return resp
	}
	if err := s.forwarder.ForwardBatch(ctx, steps); err != nil {
		resp.PartialSuccess = &coltracepb.ExportTracePartialSuccess{
			ErrorMessage: err.Error(),
		}
	}
	return resp
}

func (s *Server) handleAdminStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	stats := s.forwarder.Stats()
	payload := map[string]any{
		"version":         s.version,
		"started_at":      s.startedAt.Format(time.RFC3339),
		"uptime_seconds":  int64(time.Since(s.startedAt).Seconds()),
		"engine_url":      stats.EngineURL,
		"connected":       stats.Connected,
		"received_spans":  stats.ReceivedSpans,
		"forwarded_spans": stats.ForwardedSpans,
		"dropped_spans":   stats.DroppedSpans,
		"failed_spans":    stats.FailedSpans,
	}
	if stats.LastError != "" {
		payload["last_error"] = stats.LastError
	}
	writeJSON(w, payload)
}

func (s *Server) handleAdminOperations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	cfg := s.mapper.SnapshotConfig()
	obs := s.tally.Snapshot()
	view := policy.BuildTeamOperationsView(
		policy.TeamConfig{
			Rows:            cfg.Rows,
			Advanced:        cfg.Advanced,
			ServiceAdvanced: cfg.ServiceAdvancedMap(),
		},
		obs,
		nil,
		policy.DefaultWindowHours,
		time.Now().UTC(),
	)
	writeJSON(w, view)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func countSpans(req *coltracepb.ExportTraceServiceRequest) int {
	total := 0
	for _, rs := range req.GetResourceSpans() {
		for _, ss := range rs.GetScopeSpans() {
			total += len(ss.GetSpans())
		}
	}
	return total
}

// ListenAndServe starts the configured gRPC, HTTP, and Admin listeners and blocks until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context, grpcAddr, httpAddr, adminAddr string, logf func(string, ...any)) error {
	errCh := make(chan error, 3)

	grpcSrv, err := s.startGRPCListener(grpcAddr, errCh, logf)
	if err != nil {
		return err
	}
	httpSrv, err := startHTTPListener(httpAddr, "OTLP/HTTP", "OTLP/HTTP server", "OTLP/HTTP listening on %s (/v1/traces)", s.HTTPHandler(), errCh, logf)
	if err != nil {
		stopServersNow(grpcSrv)
		return err
	}
	adminSrv, err := startHTTPListener(adminAddr, "admin API", "admin server", "Admin API listening on http://%s (/status, /operations)", s.AdminHandler(), errCh, logf)
	if err != nil {
		stopServersNow(grpcSrv, httpSrv)
		return err
	}

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errCh:
	}

	shutdownServers(grpcSrv, httpSrv, adminSrv)
	return runErr
}

func (s *Server) startGRPCListener(addr string, errCh chan<- error, logf func(string, ...any)) (*grpc.Server, error) {
	if addr == "" {
		return nil, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen OTLP/gRPC on %s: %w", addr, err)
	}
	srv := grpc.NewServer(grpc.MaxRecvMsgSize(MaxHTTPBodyBytes))
	s.RegisterGRPC(srv)
	logf("OTLP/gRPC listening on %s", ln.Addr().String())
	go func() {
		if err := srv.Serve(ln); err != nil {
			errCh <- fmt.Errorf("OTLP/gRPC server: %w", err)
		}
	}()
	return srv, nil
}

func startHTTPListener(addr, listenLabel, serveLabel, logFormat string, handler http.Handler, errCh chan<- error, logf func(string, ...any)) (*http.Server, error) {
	if addr == "" {
		return nil, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen %s on %s: %w", listenLabel, addr, err)
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	logf(logFormat, ln.Addr().String())
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("%s: %w", serveLabel, err)
		}
	}()
	return srv, nil
}

func stopServersNow(grpcSrv *grpc.Server, httpSrvs ...*http.Server) {
	if grpcSrv != nil {
		grpcSrv.Stop()
	}
	for _, srv := range httpSrvs {
		if srv != nil {
			_ = srv.Close()
		}
	}
}

func shutdownServers(grpcSrv *grpc.Server, httpSrvs ...*http.Server) {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, srv := range httpSrvs {
		if srv != nil {
			_ = srv.Shutdown(shutdownCtx)
		}
	}
	if grpcSrv != nil {
		grpcSrv.GracefulStop()
	}
}
