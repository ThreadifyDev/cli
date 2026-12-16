package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const otelHelp = `Threadify OpenTelemetry bridge add-on

  threadify otel install [--version VERSION] [--bin-dir DIR]

This only installs the standalone threadify-otel binary. Everything else
(init, validate, start, operations, status) is run with threadify-otel itself:

  threadify-otel init [SERVICE]
  threadify-otel validate
  threadify-otel start
  threadify-otel operations
  threadify-otel status

Run "threadify-otel --help" for details.
`

const (
	defaultOtelReleaseRoot = "https://github.com/ThreadifyDev/cli/releases"
)

var semverRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func runOtelCommand(ctx context.Context, action string, args []string, _ io.Reader, out, _ io.Writer) error {
	switch action {
	case "", "help", "-h", "--help":
		return writeWrappedHelp(out, otelHelp)
	case "install":
		return runOtelInstall(ctx, args, out)
	default:
		return fmt.Errorf("`threadify otel %s` has moved: run `threadify-otel %s` (install it with `threadify otel install`)", action, action)
	}
}

func runOtelInstall(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("otel install", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var version, binDir, releaseRoot string
	fs.StringVar(&version, "version", "latest", "release version (e.g. v0.2.0 or latest)")
	fs.StringVar(&binDir, "bin-dir", "", "installation directory (defaults to ~/.local/bin)")
	fs.StringVar(&releaseRoot, "release-root", defaultOtelReleaseRoot, "GitHub releases base URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	target, ext, binaryName, err := otelReleaseTarget(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	releaseRoot = strings.TrimRight(releaseRoot, "/")

	httpClient := &http.Client{Timeout: 60 * time.Second}
	version, err = otelResolveVersion(ctx, httpClient, releaseRoot, version)
	if err != nil {
		return err
	}
	archiveName := fmt.Sprintf("threadify-otel_%s_%s.%s", version, target, ext)
	archiveBytes, err := otelDownloadVerifiedArchive(ctx, httpClient, releaseRoot, version, archiveName)
	if err != nil {
		return err
	}
	binBytes, err := extractBinaryFromArchive(archiveBytes, ext, binaryName)
	if err != nil {
		return err
	}
	dest, err := otelInstallBinary(binDir, binaryName, binBytes)
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(out, "Installed threadify-otel v%s at %s\n", version, dest); err != nil {
		return err
	}
	nextStep(out, "create a config and start the bridge", shellArg(dest)+" init")
	return nil
}

func otelResolveVersion(ctx context.Context, httpClient *http.Client, releaseRoot, version string) (string, error) {
	if version == "latest" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, releaseRoot+"/latest", nil)
		if err != nil {
			return "", err
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return "", fmt.Errorf("resolve latest release: %w", err)
		}
		resp.Body.Close()
		finalURL := resp.Request.URL.String()
		idx := strings.LastIndex(finalURL, "/tag/v")
		if idx < 0 {
			return "", fmt.Errorf("latest release URL %q did not resolve to a version tag; pass --version", finalURL)
		}
		version = finalURL[idx+len("/tag/v"):]
	}
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if !semverRE.MatchString(version) {
		return "", fmt.Errorf("version must be a stable semver release (e.g. v0.2.0), got %q", version)
	}
	return version, nil
}

func otelDownloadVerifiedArchive(ctx context.Context, httpClient *http.Client, releaseRoot, version, archiveName string) ([]byte, error) {
	downloadBase := fmt.Sprintf("%s/download/v%s", releaseRoot, version)
	checksumBytes, err := httpDownloadBytes(ctx, httpClient, downloadBase+"/checksums.txt", 1<<20)
	if err != nil {
		return nil, fmt.Errorf("download checksums.txt: %w", err)
	}
	expectedHash, err := lookupChecksum(checksumBytes, archiveName)
	if err != nil {
		return nil, err
	}
	archiveBytes, err := httpDownloadBytes(ctx, httpClient, downloadBase+"/"+archiveName, 128<<20)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", archiveName, err)
	}
	actualSum := sha256.Sum256(archiveBytes)
	actualHash := hex.EncodeToString(actualSum[:])
	if !strings.EqualFold(actualHash, expectedHash) {
		return nil, fmt.Errorf("checksum mismatch for %s (expected %s, got %s)", archiveName, expectedHash, actualHash)
	}
	return archiveBytes, nil
}

func otelInstallBinary(binDir, binaryName string, binBytes []byte) (string, error) {
	dir, err := otelResolveBinDir(binDir)
	if err != nil {
		return "", err
	}
	return otelWriteExecutableAtomic(dir, binaryName, binBytes)
}

func otelResolveBinDir(binDir string) (string, error) {
	if binDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		binDir = filepath.Join(home, ".local", "bin")
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return "", fmt.Errorf("create %s: %w", binDir, err)
	}
	return binDir, nil
}

func otelWriteExecutableAtomic(binDir, binaryName string, binBytes []byte) (string, error) {
	dest := filepath.Join(binDir, binaryName)
	tmp, err := os.CreateTemp(binDir, ".threadify-otel-install-*")
	if err != nil {
		return "", fmt.Errorf("stage binary in %s: %w", binDir, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(binBytes); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return "", fmt.Errorf("install %s: %w", dest, err)
	}
	return dest, nil
}

func otelReleaseTarget(goos, goarch string) (target, ext, binary string, err error) {
	switch goos + ":" + goarch {
	case "darwin:arm64":
		return "darwin_arm64", "tar.gz", "threadify-otel", nil
	case "linux:amd64":
		return "linux_amd64", "tar.gz", "threadify-otel", nil
	case "windows:amd64":
		return "windows_amd64", "zip", "threadify-otel.exe", nil
	default:
		return "", "", "", fmt.Errorf("no prebuilt threadify-otel binary for %s/%s (supported: darwin/arm64, linux/amd64, windows/amd64)", goos, goarch)
	}
}

func httpDownloadBytes(ctx context.Context, client *http.Client, rawURL string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("download exceeds %d bytes", maxBytes)
	}
	return data, nil
}

func lookupChecksum(checksums []byte, filename string) (string, error) {
	var found string
	for _, line := range strings.Split(string(checksums), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == filename {
			if found != "" {
				return "", fmt.Errorf("duplicate checksum entry for %s", filename)
			}
			found = fields[0]
		}
	}
	if len(found) != 64 {
		return "", fmt.Errorf("checksum for %s not found in checksums.txt", filename)
	}
	return found, nil
}

func extractBinaryFromArchive(data []byte, ext, binaryName string) ([]byte, error) {
	if ext == "zip" {
		return otelExtractZipBinary(data, binaryName)
	}
	return otelExtractTarGzBinary(data, binaryName)
}

func otelExtractZipBinary(data []byte, binaryName string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("open zip archive: %w", err)
	}
	for _, f := range zr.File {
		if f.Name == binaryName {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer rc.Close()
			return io.ReadAll(io.LimitReader(rc, 128<<20))
		}
	}
	return nil, fmt.Errorf("%s not found in zip archive", binaryName)
}

func otelExtractTarGzBinary(data []byte, binaryName string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("open tar.gz archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar archive: %w", err)
		}
		if hdr.Name == binaryName && hdr.Typeflag == tar.TypeReg {
			return io.ReadAll(io.LimitReader(tr, 128<<20))
		}
	}
	return nil, fmt.Errorf("%s not found in tar.gz archive", binaryName)
}
