package cli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

var openBrowser = func(ctx context.Context, target string) error {
	name, args := "xdg-open", []string{target}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name = "rundll32"
		args = []string{"url.dll,FileProtocolHandler", target}
	}
	return exec.CommandContext(ctx, name, args...).Run()
}
var loginPollInterval = 1500 * time.Millisecond

func login(ctx context.Context, c client, noBrowser bool, out io.Writer) error {
	// A login never sends an ambient or previously saved API key.
	c.key = ""
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	key := "tfcli_" + base64.RawURLEncoding.EncodeToString(random[:])
	sum := sha256.Sum256([]byte(key))
	body, _ := json.Marshal(map[string]string{"credential_hash": hex.EncodeToString(sum[:])})
	response, err := c.request(ctx, "POST", "/auth/cli/start", "application/json", body)
	if err != nil {
		return err
	}
	var start struct {
		ID      string    `json:"transaction_id"`
		Poll    string    `json:"poll_token"`
		URL     string    `json:"verification_url"`
		Expires time.Time `json:"expires_at"`
	}
	if err = json.Unmarshal(response, &start); err != nil {
		return err
	}
	target, e := url.Parse(start.URL)
	if e != nil || target.Hostname() == "" || target.User != nil || (target.Scheme != "https" && !(target.Scheme == "http" && (target.Hostname() == "localhost" || net.ParseIP(target.Hostname()).IsLoopback()))) || start.ID == "" || start.Poll == "" || start.Expires.Before(time.Now()) || start.Expires.After(time.Now().Add(10*time.Minute)) {
		return fmt.Errorf("Engine returned an invalid login transaction")
	}
	fmt.Fprintln(out, "Open this URL to sign in and approve this CLI:")
	fmt.Fprintln(out, start.URL)
	if !noBrowser {
		if err := openBrowser(ctx, start.URL); err != nil {
			fmt.Fprintln(out, "Could not open a browser automatically; use the URL above.")
		}
	}
	deadline, cancel := context.WithDeadline(ctx, start.Expires)
	defer cancel()
	body, _ = json.Marshal(map[string]string{"transaction_id": start.ID, "poll_token": start.Poll})
	for {
		response, err = c.request(deadline, "POST", "/auth/cli/poll", "application/json", body)
		if err != nil {
			return fmt.Errorf("login not completed: %w", err)
		}
		var poll struct {
			Status  string    `json:"status"`
			ID      string    `json:"credential_id"`
			Expires time.Time `json:"expires_at"`
		}
		if err = json.Unmarshal(response, &poll); err != nil {
			return err
		}
		if poll.Status == "authenticated" {
			if poll.ID == "" || !poll.Expires.After(time.Now()) {
				return fmt.Errorf("invalid CLI credential result")
			}
			cfg := configuration{EngineURL: c.base, APIKey: key, CredentialID: poll.ID, ExpiresAt: poll.Expires}
			if err = saveConfig(cfg); err != nil {
				c.key = key
				_, _ = c.request(ctx, "POST", "/auth/cli/revoke", "application/json", []byte(`{}`))
				return fmt.Errorf("could not save login: %w", err)
			}
			fmt.Fprintln(out, "Signed in. CLI credential saved; run threadify whoami to inspect your identity.")
			return nil
		}
		if poll.Status != "pending" {
			return fmt.Errorf("Engine returned an invalid login status")
		}
		timer := time.NewTimer(loginPollInterval)
		select {
		case <-deadline.Done():
			timer.Stop()
			return fmt.Errorf("login cancelled or expired; run threadify login again")
		case <-timer.C:
		}
	}
}

func loginWithAPIKey(ctx context.Context, c client, out io.Writer) error {
	key := strings.TrimSpace(c.key)
	if key == "" {
		return fmt.Errorf("API key cannot be empty")
	}
	c.key = key
	if _, err := c.request(ctx, "GET", "/auth/cli/whoami", "application/json", nil); err != nil {
		return fmt.Errorf("API key verification failed: %w", err)
	}
	cfg := configuration{EngineURL: c.base, APIKey: key}
	if err := saveConfig(cfg); err != nil {
		return fmt.Errorf("could not save login: %w", err)
	}
	fmt.Fprintln(out, "Signed in with API key. Saved to CLI config; run threadify whoami to inspect your identity.")
	return nil
}

func logout(ctx context.Context, cfg configuration, timeout time.Duration, out io.Writer) error {
	if cfg.CredentialID == "" {
		fmt.Fprintln(out, "No managed CLI login is saved. Configured API keys are unchanged.")
		return nil
	}
	base, err := engineURL(cfg.EngineURL)
	if err != nil {
		return err
	}
	c := client{base: base, key: cfg.APIKey, timeout: timeout}
	if _, err = c.request(ctx, "POST", "/auth/cli/revoke", "application/json", []byte(`{}`)); err != nil {
		return fmt.Errorf("logout failed; saved login retained for retry: %w", err)
	}
	cfg.APIKey = ""
	cfg.CredentialID = ""
	cfg.ExpiresAt = time.Time{}
	if err = saveConfig(cfg); err != nil {
		return err
	}
	fmt.Fprintln(out, "Signed out. Saved CLI credential revoked.")
	if os.Getenv("THREADIFY_API_KEY") != "" {
		fmt.Fprintln(out, "THREADIFY_API_KEY remains set and can authenticate future commands.")
	}
	return nil
}

// Global connection flags may precede the resource group, as in fused-cli.
func clientArguments(args []string) ([]string, error) {
	var global []string
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		flag := strings.SplitN(args[0], "=", 2)[0]
		switch flag {
		case "--api-url", "--engine-url", "--url", "--key", "--timeout":
		default:
			return nil, fmt.Errorf("unknown global flag %s", flag)
		}
		global = append(global, args[0])
		if strings.Contains(args[0], "=") {
			args = args[1:]
		} else {
			if len(args) < 2 {
				return nil, fmt.Errorf("%s requires a value", flag)
			}
			global = append(global, args[1])
			args = args[2:]
		}
	}
	return append(args, global...), nil
}
