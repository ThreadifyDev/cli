package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOtelInitAndValidate(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "threadify-otel.yaml")

	var out, errOut bytes.Buffer
	require.NoError(t, Run(context.Background(), []string{"otel", "init", "--file", cfgPath}, strings.NewReader(""), &out, &errOut))
	require.Contains(t, out.String(), cfgPath)

	// Re-running without --force fails.
	out.Reset()
	err := Run(context.Background(), []string{"otel", "init", "--file", cfgPath}, strings.NewReader(""), &out, &errOut)
	require.Error(t, err)

	// Validate generated starter YAML.
	out.Reset()
	require.NoError(t, Run(context.Background(), []string{"otel", "validate", "--config", cfgPath, "--json"}, strings.NewReader(""), &out, &errOut))
	var res map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &res))
	require.Equal(t, true, res["valid"])

	// Duplicate rows fail validation.
	badPath := filepath.Join(tmp, "bad.yaml")
	require.NoError(t, os.WriteFile(badPath, []byte("rows:\n  - service: a\n    operation: b\n  - service: a\n    operation: b\n"), 0o600))
	require.Error(t, Run(context.Background(), []string{"otel", "validate", "--config", badPath}, strings.NewReader(""), &out, &errOut))
}

func TestOtelAdminOperationsAndStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/status":
			_, _ = w.Write([]byte(`{"connected":true,"forwarded_spans":5,"dropped_spans":10}`))
		case "/operations":
			_, _ = w.Write([]byte(`{"operations":[{"service":"payments","operation":"POST /refunds","ticked":true,"span_count":5,"attributes":[{"name":"order.id"}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var out, errOut bytes.Buffer
	require.NoError(t, Run(context.Background(), []string{"otel", "status", "--admin-url", srv.URL, "--json"}, strings.NewReader(""), &out, &errOut))
	require.Contains(t, out.String(), `"forwarded_spans":5`)

	out.Reset()
	require.NoError(t, Run(context.Background(), []string{"otel", "operations", "--admin-url", srv.URL}, strings.NewReader(""), &out, &errOut))
	require.Contains(t, out.String(), "payments")
	require.Contains(t, out.String(), "POST /refunds")
	require.Contains(t, out.String(), "order.id")
}

func TestOtelInstallDownloadsAndVerifiesChecksum(t *testing.T) {
	target, ext, binName, err := otelReleaseTarget(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skip(err.Error())
	}

	payload := []byte("#!/bin/sh\necho threadify-otel test\n")
	var archiveBuf bytes.Buffer
	if ext == "zip" {
		zw := zip.NewWriter(&archiveBuf)
		fw, zErr := zw.Create(binName)
		require.NoError(t, zErr)
		_, zErr = fw.Write(payload)
		require.NoError(t, zErr)
		require.NoError(t, zw.Close())
	} else {
		gz := gzip.NewWriter(&archiveBuf)
		tw := tar.NewWriter(gz)
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: binName, Mode: 0o755, Size: int64(len(payload)), Typeflag: tar.TypeReg}))
		_, tErr := tw.Write(payload)
		require.NoError(t, tErr)
		require.NoError(t, tw.Close())
		require.NoError(t, gz.Close())
	}
	sum := sha256.Sum256(archiveBuf.Bytes())
	archiveName := fmt.Sprintf("threadify-otel_0.2.0_%s.%s", target, ext)
	checksums := fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), archiveName)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/download/v0.2.0/checksums.txt":
			_, _ = w.Write([]byte(checksums))
		case "/download/v0.2.0/" + archiveName:
			_, _ = w.Write(archiveBuf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	binDir := t.TempDir()
	var out, errOut bytes.Buffer
	require.NoError(t, Run(context.Background(), []string{
		"otel", "install",
		"--version", "v0.2.0",
		"--bin-dir", binDir,
		"--release-root", srv.URL,
	}, strings.NewReader(""), &out, &errOut))
	require.Contains(t, out.String(), "Installed threadify-otel v0.2.0")
	got, rErr := os.ReadFile(filepath.Join(binDir, binName))
	require.NoError(t, rErr)
	require.Equal(t, payload, got)
}
