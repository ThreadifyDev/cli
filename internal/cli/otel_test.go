package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

func TestOtelMovedCommandsPointToStandaloneBinary(t *testing.T) {
	for _, cmd := range []string{"init", "validate", "start", "operations", "status"} {
		var out, errOut bytes.Buffer
		err := Run(context.Background(), []string{"otel", cmd}, strings.NewReader(""), &out, &errOut)
		require.Error(t, err)
		require.Contains(t, err.Error(), "threadify-otel "+cmd)
	}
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
