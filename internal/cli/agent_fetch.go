package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	fetchURLTimeout    = 15 * time.Second
	maxFetchURLBytes   = maxReadBytes // 32 KiB body cap matching repo_read_file
	fetchURLUserAgent  = "threadify-cli-agent"
	fetchURLAcceptHdr  = "application/json, application/yaml, text/markdown, text/plain, text/html;q=0.8, */*;q=0.1"
	maxAllowedUserURLs = 128
)

var userMessageURLRE = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `]+`)

var binaryFetchMediaTypes = map[string]bool{
	"application/octet-stream": true,
	"application/pdf":          true,
	"application/zip":          true,
	"application/gzip":         true,
	"application/x-tar":        true,
	"application/wasm":         true,
}

func trimTrailingURLPunctuation(raw string) string {
	s := raw
	for len(s) > 0 {
		last := s[len(s)-1]
		if strings.ContainsRune(".,;:!?'\"", rune(last)) {
			s = s[:len(s)-1]
			continue
		}
		if unbalancedCloser(s, last) {
			s = s[:len(s)-1]
			continue
		}
		break
	}
	return s
}

func unbalancedCloser(s string, last byte) bool {
	var open byte
	switch last {
	case ')':
		open = '('
	case ']':
		open = '['
	case '}':
		open = '{'
	default:
		return false
	}
	return strings.Count(s, string(last)) > strings.Count(s, string(open))
}

// canonicalizeFetchURL validates and normalizes an http(s) URL into an exact
// matching key (stripping fragments and normalizing bare root slash) and the
// cleaned URL to fetch. Embedded credentials are rejected.
func canonicalizeFetchURL(raw string) (canonicalKey, fetchURL string, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", errors.New("url is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", "", fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", errors.New("only http:// and https:// URLs are supported")
	}
	if u.Hostname() == "" {
		return "", "", errors.New("URL must include a hostname")
	}
	if u.User != nil {
		return "", "", errors.New("URLs with embedded credentials are not supported")
	}
	u.Scheme = scheme
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	fetchURL = u.String()

	keyCopy := *u
	if keyCopy.Path == "/" {
		keyCopy.Path = ""
		keyCopy.RawPath = ""
	}
	return keyCopy.String(), fetchURL, nil
}

// extractUserURLs returns deduplicated, validated http(s) URLs explicitly
// present in a user message.
func extractUserURLs(text string) [][2]string {
	matches := userMessageURLRE.FindAllString(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matches))
	out := make([][2]string, 0, len(matches))
	for _, m := range matches {
		candidate := trimTrailingURLPunctuation(m)
		key, normalized, err := canonicalizeFetchURL(candidate)
		if err != nil {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, [2]string{key, normalized})
	}
	return out
}

func (s *repoSandbox) recordUserURLs(text string) {
	found := extractUserURLs(text)
	if len(found) == 0 {
		return
	}
	if s.userURLs == nil {
		s.userURLs = make(map[string]string, len(found))
	}
	for _, pair := range found {
		if len(s.userURLs) >= maxAllowedUserURLs {
			break
		}
		s.userURLs[pair[0]] = pair[1]
	}
}

func (s *repoSandbox) clearUserURLs() {
	s.userURLs = nil
}

func (s *repoSandbox) lookupAllowedUserURL(raw string) (string, error) {
	key, _, err := canonicalizeFetchURL(raw)
	if err != nil {
		return "", err
	}
	allowed, ok := s.userURLs[key]
	if !ok {
		return "", errors.New("URL was not provided in a user message in this session; only exact URLs sent by the user can be fetched")
	}
	return allowed, nil
}

func (s *repoSandbox) fetchClient() *http.Client {
	if s.fetchHTTPClient != nil {
		return s.fetchHTTPClient
	}
	return &http.Client{
		Timeout:       fetchURLTimeout,
		CheckRedirect: rejectRedirects,
	}
}

func isBinaryMediaType(contentType string) (string, bool) {
	if strings.TrimSpace(contentType) == "" {
		return "", false
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = strings.TrimSpace(strings.Split(contentType, ";")[0])
	}
	mediaType = strings.ToLower(mediaType)
	if binaryFetchMediaTypes[mediaType] {
		return mediaType, true
	}
	for _, prefix := range []string{"image/", "audio/", "video/", "font/"} {
		if strings.HasPrefix(mediaType, prefix) {
			return mediaType, true
		}
	}
	return mediaType, false
}

func isBinaryFetchPayload(body []byte) bool {
	sample := body
	if len(sample) > binaryCheckBytes {
		sample = sample[:binaryCheckBytes]
	}
	return bytes.IndexByte(sample, 0) >= 0 || (len(sample) > 0 && !utf8.Valid(sample))
}

func (s *repoSandbox) redactFetchText(text string) string {
	if s.client != nil && s.client.key != "" {
		return redact(text, s.client.key)
	}
	return text
}

func (s *repoSandbox) toolFetchURL(ctx context.Context, args map[string]any) map[string]any {
	ui := s.activeUI()
	rawURL := strings.TrimSpace(argString(args, "url"))
	targetURL, err := s.lookupAllowedUserURL(rawURL)
	if err != nil {
		ui.PrintLocalTool("fetch_url", fmt.Sprintf("%s (%s)", truncateRunes(fallbackLabel(rawURL, "(empty)"), 40), truncateRunes(err.Error(), 48)), false)
		return map[string]any{"ok": false, "error": err.Error()}
	}

	reqCtx, cancel := context.WithTimeout(ctx, fetchURLTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		ui.PrintLocalTool("fetch_url", fmt.Sprintf("%s (invalid request)", truncateRunes(targetURL, 48)), false)
		return map[string]any{"ok": false, "error": err.Error()}
	}
	req.Header.Set("Accept", fetchURLAcceptHdr)
	req.Header.Set("User-Agent", fetchURLUserAgent)

	resp, err := s.fetchClient().Do(req)
	if err != nil {
		msg := s.redactFetchText(err.Error())
		ui.PrintLocalTool("fetch_url", fmt.Sprintf("%s (%s)", truncateRunes(targetURL, 40), truncateRunes(msg, 48)), false)
		return map[string]any{"ok": false, "error": fmt.Sprintf("HTTP GET failed: %s", msg)}
	}
	defer resp.Body.Close()

	return s.formatFetchResponse(targetURL, resp, ui)
}

func (s *repoSandbox) formatFetchResponse(targetURL string, resp *http.Response, ui *agentUI) map[string]any {
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		ui.PrintLocalTool("fetch_url", fmt.Sprintf("%s (%d redirect)", truncateRunes(targetURL, 44), resp.StatusCode), true)
		return map[string]any{
			"ok":                true,
			"url":               targetURL,
			"status_code":       resp.StatusCode,
			"redirect_location": loc,
			"note":              "Redirect was not followed automatically; ask the user to paste the destination URL if needed.",
		}
	}

	contentType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if mediaType, isBin := isBinaryMediaType(contentType); isBin {
		ui.PrintLocalTool("fetch_url", fmt.Sprintf("%s (binary: %s)", truncateRunes(targetURL, 40), mediaType), false)
		return map[string]any{
			"ok":           false,
			"url":          targetURL,
			"status_code":  resp.StatusCode,
			"content_type": contentType,
			"error":        fmt.Sprintf("URL returned binary content (%s); download it locally and pass --doc PATH instead", mediaType),
		}
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchURLBytes+1))
	if err != nil {
		msg := s.redactFetchText(err.Error())
		ui.PrintLocalTool("fetch_url", fmt.Sprintf("%s (read error)", truncateRunes(targetURL, 44)), false)
		return map[string]any{"ok": false, "error": fmt.Sprintf("read response body: %s", msg)}
	}
	truncated := len(raw) > maxFetchURLBytes
	if truncated {
		raw = raw[:maxFetchURLBytes]
	}
	if isBinaryFetchPayload(raw) {
		ui.PrintLocalTool("fetch_url", fmt.Sprintf("%s (binary payload)", truncateRunes(targetURL, 44)), false)
		return map[string]any{
			"ok":           false,
			"url":          targetURL,
			"status_code":  resp.StatusCode,
			"content_type": contentType,
			"error":        "URL returned binary or non-UTF-8 content; download it locally and pass --doc PATH instead",
		}
	}

	body := s.redactFetchText(string(raw))
	ui.PrintLocalTool("fetch_url", fmt.Sprintf("%s (%d, %dB)", truncateRunes(targetURL, 44), resp.StatusCode, len(raw)), resp.StatusCode < 400)
	return map[string]any{
		"ok":           true,
		"url":          targetURL,
		"status_code":  resp.StatusCode,
		"content_type": contentType,
		"content":      body,
		"bytes":        len(raw),
		"truncated":    truncated,
	}
}
