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
)

const aiHelp = `Threadify AI gateway commands

  threadify ai status [--json]
  threadify ai set [--enabled true|false] [--base-url URL] [--model ID]
                   [--decision-model ID | --clear-decision-model]
                   [--api-key KEY | --api-key-stdin | --clear-api-key]
                   [--ca-file PATH | --clear-ca]
                   [--cert-file PATH --key-file PATH | --clear-client-tls] [--json]
  threadify ai test [--base-url URL] [--model ID] [--decision-model ID]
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

type aiCommandFlags struct {
	cf                 clientFlags
	jsonOut            bool
	enabledStr         string
	baseURL            string
	model              string
	decisionModel      string
	clearDecisionModel bool
	apiKey             string
	apiKeyStdin        bool
	clearAPIKey        bool
	caFile             string
	clearCA            bool
	certFile           string
	keyFile            string
	clearClientTLS     bool
}

func aiParseFlags(action string, args []string, stderr io.Writer) (aiCommandFlags, bool, error) {
	f := flag.NewFlagSet("threadify ai "+action, flag.ContinueOnError)
	f.SetOutput(stderr)
	var fl aiCommandFlags
	addClientFlags(f, &fl.cf)
	f.BoolVar(&fl.jsonOut, "json", false, "output JSON")
	f.StringVar(&fl.enabledStr, "enabled", "", "enable or disable AI (true|false)")
	f.StringVar(&fl.baseURL, "base-url", "", "AI model gateway base URL (e.g. https://ai-gateway.internal/v1)")
	f.StringVar(&fl.model, "model", "", "model identifier served by the gateway")
	f.StringVar(&fl.decisionModel, "decision-model", "", "decision model identifier for ctx.decide (POST /decisions)")
	f.BoolVar(&fl.clearDecisionModel, "clear-decision-model", false, "clear stored decision model override")
	f.StringVar(&fl.apiKey, "api-key", "", "optional gateway bearer API key")
	f.BoolVar(&fl.apiKeyStdin, "api-key-stdin", false, "read optional gateway bearer API key from stdin")
	f.BoolVar(&fl.clearAPIKey, "clear-api-key", false, "remove stored gateway bearer API key")
	f.StringVar(&fl.caFile, "ca-file", "", "path to private CA certificate PEM file")
	f.BoolVar(&fl.clearCA, "clear-ca", false, "remove stored private CA certificate")
	f.StringVar(&fl.certFile, "cert-file", "", "path to mTLS client certificate PEM file")
	f.StringVar(&fl.keyFile, "key-file", "", "path to mTLS client private key PEM file")
	f.BoolVar(&fl.clearClientTLS, "clear-client-tls", false, "remove stored mTLS client certificate and private key")
	f.Usage = func() { fmt.Fprint(stderr, aiHelp) }

	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return fl, true, nil
		}
		return fl, false, err
	}
	if f.NArg() > 0 {
		return fl, false, fmt.Errorf("unexpected argument %q; run `threadify ai help`", f.Arg(0))
	}
	if fl.cf.timeout <= 0 {
		return fl, false, fmt.Errorf("timeout must be positive")
	}
	return fl, false, nil
}

func runAICommand(ctx context.Context, action string, args []string, in io.Reader, out, stderr io.Writer) error {
	if isHelpAction(action) {
		return writeWrappedHelp(out, aiHelp)
	}
	fl, showedHelp, err := aiParseFlags(action, args, stderr)
	if err != nil || showedHelp {
		return err
	}
	c, err := resolveClient(fl.cf)
	if err != nil {
		return err
	}
	switch action {
	case "status":
		return aiRunStatus(ctx, c, fl.jsonOut, out)
	case "reset":
		return aiRunReset(ctx, c, fl.jsonOut, out)
	case "set", "test":
		return aiRunSetOrTest(ctx, c, action, fl, in, out)
	default:
		return fmt.Errorf("unknown ai subcommand %q; run `threadify ai help`", action)
	}
}

func aiRunStatus(ctx context.Context, c client, jsonOut bool, out io.Writer) error {
	raw, err := c.readDocument(ctx, `query { aiSettings }`, "aiSettings", nil)
	if err != nil {
		return err
	}
	return printAISettings(out, raw, jsonOut)
}

func aiRunReset(ctx context.Context, c client, jsonOut bool, out io.Writer) error {
	raw, err := c.request(ctx, "DELETE", "/v1/engine/settings/ai", "application/json", nil)
	if err != nil {
		return err
	}
	return printAISettings(out, raw, jsonOut)
}

func aiRunSetOrTest(ctx context.Context, c client, action string, fl aiCommandFlags, in io.Reader, out io.Writer) error {
	payload, err := aiBuildSettingsPayload(action, fl, in)
	if err != nil {
		return err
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
		return printAISettings(out, raw, fl.jsonOut)
	}
	raw, err := c.request(ctx, "POST", "/v1/engine/settings/ai/test", "application/json", body)
	if err != nil {
		return err
	}
	return printAITestResult(out, raw, fl.jsonOut)
}

func aiBuildSettingsPayload(action string, fl aiCommandFlags, in io.Reader) (map[string]any, error) {
	if fl.apiKey != "" && fl.apiKeyStdin {
		return nil, fmt.Errorf("choose only one of --api-key or --api-key-stdin")
	}
	payload := map[string]any{}
	aiApplyGatewayFlags(payload, action, fl)
	if err := aiApplyEnabledFlag(payload, fl.enabledStr); err != nil {
		return nil, err
	}
	if trimmedModel := strings.TrimSpace(fl.model); trimmedModel != "" {
		payload["model"] = trimmedModel
	}
	if err := aiApplyDecisionModelFlag(payload, fl); err != nil {
		return nil, err
	}
	if err := aiApplyAPIKeyFlag(payload, fl, in); err != nil {
		return nil, err
	}
	if err := aiApplyCAFlag(payload, fl); err != nil {
		return nil, err
	}
	if err := aiApplyClientTLSFlag(payload, fl); err != nil {
		return nil, err
	}
	return payload, nil
}

func aiApplyDecisionModelFlag(payload map[string]any, fl aiCommandFlags) error {
	trimmed := strings.TrimSpace(fl.decisionModel)
	if trimmed != "" && fl.clearDecisionModel {
		return fmt.Errorf("choose only one of --decision-model or --clear-decision-model")
	}
	if fl.clearDecisionModel {
		payload["decision_model"] = ""
		return nil
	}
	if trimmed != "" {
		payload["decision_model"] = trimmed
	}
	return nil
}

func aiApplyGatewayFlags(payload map[string]any, action string, fl aiCommandFlags) {
	if trimmedURL := strings.TrimSpace(fl.baseURL); trimmedURL != "" {
		payload["base_url"] = trimmedURL
		payload["auth"] = "custom"
	} else if action == "set" {
		payload["auth"] = "custom"
	}
}

func aiApplyEnabledFlag(payload map[string]any, enabledStr string) error {
	if enabledStr == "" {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(enabledStr)) {
	case "true", "1":
		payload["enabled"] = true
	case "false", "0":
		payload["enabled"] = false
	default:
		return fmt.Errorf("--enabled must be true or false")
	}
	return nil
}

func aiApplyAPIKeyFlag(payload map[string]any, fl aiCommandFlags, in io.Reader) error {
	if fl.clearAPIKey {
		payload["clear_api_key"] = true
		return nil
	}
	if fl.apiKeyStdin {
		keyBytes, err := io.ReadAll(io.LimitReader(in, 8192))
		if err != nil {
			return err
		}
		keyVal := strings.TrimSpace(string(keyBytes))
		if keyVal == "" {
			return fmt.Errorf("empty gateway API key on stdin")
		}
		payload["api_key"] = keyVal
		return nil
	}
	if fl.apiKey != "" {
		payload["api_key"] = fl.apiKey
	}
	return nil
}

func aiApplyCAFlag(payload map[string]any, fl aiCommandFlags) error {
	if fl.clearCA {
		payload["clear_ca_cert"] = true
		return nil
	}
	if fl.caFile != "" {
		pemText, err := readPEMFile(fl.caFile, "--ca-file")
		if err != nil {
			return err
		}
		payload["ca_cert_pem"] = pemText
	}
	return nil
}

func aiApplyClientTLSFlag(payload map[string]any, fl aiCommandFlags) error {
	if fl.clearClientTLS {
		payload["clear_client_tls"] = true
		return nil
	}
	if (fl.certFile == "") != (fl.keyFile == "") {
		return fmt.Errorf("--cert-file and --key-file must be provided together for mTLS")
	}
	if fl.certFile == "" {
		return nil
	}
	certText, err := readPEMFile(fl.certFile, "--cert-file")
	if err != nil {
		return err
	}
	keyText, err := readPEMFile(fl.keyFile, "--key-file")
	if err != nil {
		return err
	}
	payload["client_cert_pem"] = certText
	payload["client_key_pem"] = keyText
	return nil
}

func aiDefaultText(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func aiFormatTLS(hasCACert, mtlsConfigured bool) string {
	tls := []string{}
	if hasCACert {
		tls = append(tls, "custom CA")
	}
	if mtlsConfigured {
		tls = append(tls, "mTLS")
	}
	if len(tls) == 0 {
		tls = append(tls, "system defaults")
	}
	return strings.Join(tls, ", ")
}

func aiFormatSource(source string) string {
	if source == "" || source == "unset" {
		return "defaults (nothing configured yet)"
	}
	return source
}

func printAISettings(out io.Writer, raw []byte, jsonOut bool) error {
	if jsonOut {
		return printRawJSON(out, raw)
	}
	var s struct {
		Enabled       bool   `json:"enabled"`
		Source        string `json:"source"`
		AgentMode     string `json:"agent_mode"`
		Auth          string `json:"auth"`
		BaseURL       string `json:"base_url"`
		Model         string `json:"model"`
		DecisionModel string `json:"decision_model"`
		HasAPIKey     bool   `json:"has_api_key"`
		TLS           struct {
			HasCACert      bool `json:"has_ca_cert"`
			MTLSConfigured bool `json:"mtls_configured"`
		} `json:"tls"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	if s.Enabled {
		fmt.Fprintln(out, "AI is on")
	} else {
		fmt.Fprintln(out, "AI is off")
	}
	key := "no API key"
	if s.HasAPIKey {
		key = "API key set"
	}
	writeTable(out, nil, [][]string{
		{"  Gateway", aiDefaultText(s.BaseURL, "not set")},
		{"  Model", aiDefaultText(s.Model, "not set")},
		{"  Decision model", aiDefaultText(s.DecisionModel, "not set")},
		{"  Auth", s.Auth + ", " + key},
		{"  Agent mode", orDash(s.AgentMode)},
		{"  TLS", aiFormatTLS(s.TLS.HasCACert, s.TLS.MTLSConfigured)},
		{"  Settings", aiFormatSource(s.Source)},
	})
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
		status := "AI gateway answered"
		if !res.OK {
			status = "AI gateway test failed"
		}
		fmt.Fprintf(out, "%s: %s (%d ms", status, res.Message, res.LatencyMs)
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
