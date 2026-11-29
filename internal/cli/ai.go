package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const aiHelp = `Threadify AI gateway commands

  threadify ai status [--json]
  threadify ai set [--enabled true|false] [--base-url URL] [--model ID]
                   [--api-key KEY | --api-key-stdin | --clear-api-key]
                   [--ca-file PATH | --clear-ca]
                   [--cert-file PATH --key-file PATH | --clear-client-tls] [--json]
  threadify ai test [--base-url URL] [--model ID]
                    [--api-key KEY | --api-key-stdin]
                    [--ca-file PATH] [--cert-file PATH --key-file PATH] [--json]
  threadify ai reset [--json]
`

func readPEMFile(path, flagName string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", flagName, err)
	}
	return string(b), nil
}

func printRawJSON(out io.Writer, raw []byte) error {
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return err
	}
	return encodeJSON(out, parsed)
}

func runAICommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if action == "" || action == "help" || action == "--help" || action == "-h" {
		_, err := io.WriteString(out, aiHelp)
		return err
	}

	f := flag.NewFlagSet("threadify ai "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	endpoint := f.String("engine-url", "", "Engine base URL")
	f.StringVar(endpoint, "api-url", "", "Engine base URL")
	explicitKey := f.String("key", "", "Engine API key override")
	timeout := f.Duration("timeout", 30*time.Second, "request timeout")
	jsonOut := f.Bool("json", false, "output JSON")

	enabledStr := f.String("enabled", "", "enable or disable AI (true|false)")
	baseURL := f.String("base-url", "", "AI model gateway base URL (e.g. https://ai-gateway.internal/v1)")
	model := f.String("model", "", "model identifier served by the gateway")
	apiKey := f.String("api-key", "", "optional gateway bearer API key")
	apiKeyStdin := f.Bool("api-key-stdin", false, "read optional gateway bearer API key from stdin")
	clearAPIKey := f.Bool("clear-api-key", false, "remove stored gateway bearer API key")
	caFile := f.String("ca-file", "", "path to private CA certificate PEM file")
	clearCA := f.Bool("clear-ca", false, "remove stored private CA certificate")
	certFile := f.String("cert-file", "", "path to mTLS client certificate PEM file")
	keyFile := f.String("key-file", "", "path to mTLS client private key PEM file")
	clearClientTLS := f.Bool("clear-client-tls", false, "remove stored mTLS client certificate and private key")
	f.Usage = func() { fmt.Fprint(stderr, aiHelp) }

	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; run `threadify ai help`", f.Arg(0))
	}
	if *timeout <= 0 {
		return fmt.Errorf("timeout must be positive")
	}

	c, err := resolveRuleClient(*endpoint, *explicitKey, *timeout)
	if err != nil {
		return err
	}

	switch action {
	case "status":
		raw, err := c.readDocument(ctx, `query { aiSettings }`, "aiSettings", nil)
		if err != nil {
			return err
		}
		return printAISettings(out, raw, *jsonOut)

	case "reset":
		raw, err := c.request(ctx, "DELETE", "/v1/engine/settings/ai", "application/json", nil)
		if err != nil {
			return err
		}
		return printAISettings(out, raw, *jsonOut)

	case "set", "test":
		if *apiKey != "" && *apiKeyStdin {
			return fmt.Errorf("choose only one of --api-key or --api-key-stdin")
		}
		payload := map[string]any{}
		if trimmedURL := strings.TrimSpace(*baseURL); trimmedURL != "" {
			payload["base_url"] = trimmedURL
			payload["auth"] = "custom"
		} else if action == "set" {
			payload["auth"] = "custom"
		}
		if *enabledStr != "" {
			switch strings.ToLower(strings.TrimSpace(*enabledStr)) {
			case "true", "1":
				payload["enabled"] = true
			case "false", "0":
				payload["enabled"] = false
			default:
				return fmt.Errorf("--enabled must be true or false")
			}
		}
		if trimmedModel := strings.TrimSpace(*model); trimmedModel != "" {
			payload["model"] = trimmedModel
		}
		if *clearAPIKey {
			payload["clear_api_key"] = true
		} else if *apiKeyStdin {
			keyBytes, err := io.ReadAll(io.LimitReader(in, 8192))
			if err != nil {
				return err
			}
			keyVal := strings.TrimSpace(string(keyBytes))
			if keyVal == "" {
				return fmt.Errorf("empty gateway API key on stdin")
			}
			payload["api_key"] = keyVal
		} else if *apiKey != "" {
			payload["api_key"] = *apiKey
		}

		if *clearCA {
			payload["clear_ca_cert"] = true
		} else if *caFile != "" {
			pemText, err := readPEMFile(*caFile, "--ca-file")
			if err != nil {
				return err
			}
			payload["ca_cert_pem"] = pemText
		}

		if *clearClientTLS {
			payload["clear_client_tls"] = true
		} else {
			if (*certFile == "") != (*keyFile == "") {
				return fmt.Errorf("--cert-file and --key-file must be provided together for mTLS")
			}
			if *certFile != "" {
				certText, err := readPEMFile(*certFile, "--cert-file")
				if err != nil {
					return err
				}
				keyText, err := readPEMFile(*keyFile, "--key-file")
				if err != nil {
					return err
				}
				payload["client_cert_pem"] = certText
				payload["client_key_pem"] = keyText
			}
		}

		body, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		if action == "set" {
			raw, err := c.request(ctx, "PUT", "/v1/engine/settings/ai", "application/json", body)
			if err != nil {
				return err
			}
			return printAISettings(out, raw, *jsonOut)
		}

		raw, err := c.request(ctx, "POST", "/v1/engine/settings/ai/test", "application/json", body)
		if err != nil {
			return err
		}
		return printAITestResult(out, raw, *jsonOut)

	default:
		return fmt.Errorf("unknown ai subcommand %q; run `threadify ai help`", action)
	}
}

func printAISettings(out io.Writer, raw []byte, jsonOut bool) error {
	if jsonOut {
		return printRawJSON(out, raw)
	}
	var s struct {
		Enabled   bool   `json:"enabled"`
		Source    string `json:"source"`
		AgentMode string `json:"agent_mode"`
		Auth      string `json:"auth"`
		BaseURL   string `json:"base_url"`
		Model     string `json:"model"`
		HasAPIKey bool   `json:"has_api_key"`
		TLS       struct {
			HasCACert      bool `json:"has_ca_cert"`
			MTLSConfigured bool `json:"mtls_configured"`
		} `json:"tls"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	fmt.Fprintf(out, "AI enabled:  %v\n", s.Enabled)
	fmt.Fprintf(out, "Source:      %s\n", s.Source)
	fmt.Fprintf(out, "Agent mode:  %s\n", s.AgentMode)
	fmt.Fprintf(out, "Auth:        %s\n", s.Auth)
	if s.BaseURL != "" {
		fmt.Fprintf(out, "Gateway URL: %s\n", s.BaseURL)
	}
	if s.Model != "" {
		fmt.Fprintf(out, "Model:       %s\n", s.Model)
	}
	fmt.Fprintf(out, "API key:     %v\n", s.HasAPIKey)
	fmt.Fprintf(out, "Custom CA:   %v\n", s.TLS.HasCACert)
	fmt.Fprintf(out, "mTLS:        %v\n", s.TLS.MTLSConfigured)
	return nil
}

func printAITestResult(out io.Writer, raw []byte, jsonOut bool) error {
	var res struct {
		OK         bool   `json:"ok"`
		StatusCode int    `json:"status_code"`
		LatencyMs  int64  `json:"latency_ms"`
		MTLS       bool   `json:"mtls"`
		Message    string `json:"message"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	if jsonOut {
		if err := printRawJSON(out, raw); err != nil {
			return err
		}
	} else {
		status := "OK"
		if !res.OK {
			status = "FAILED"
		}
		fmt.Fprintf(out, "[%s] %s (%d ms", status, res.Message, res.LatencyMs)
		if res.MTLS {
			fmt.Fprint(out, ", mTLS")
		}
		if res.StatusCode > 0 {
			fmt.Fprintf(out, ", HTTP %d", res.StatusCode)
		}
		fmt.Fprintln(out, ")")
	}
	if !res.OK {
		return fmt.Errorf("AI gateway test failed: %s", res.Message)
	}
	return nil
}
