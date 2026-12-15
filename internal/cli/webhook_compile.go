package cli

import (
	"fmt"
	"os"
	"strings"
)

type compiledWebhook struct {
	File     string
	Name     string
	Source   string
	Compiled string
}

// compileWebhookFile reads and compiles a TypeScript `.webhook.ts` file into
// CommonJS JavaScript in-process using embedded esbuild (no Node.js required).
func compileWebhookFile(filePath string) (compiledWebhook, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return compiledWebhook{}, fmt.Errorf("read webhook %q: %w", filePath, err)
	}
	if len(data) > 4<<20 {
		return compiledWebhook{}, fmt.Errorf("webhook %q exceeds 4 MiB", filePath)
	}
	return compileWebhookSource(string(data), filePath)
}

func compileWebhookSource(source, filePath string) (compiledWebhook, error) {
	if strings.TrimSpace(source) == "" {
		return compiledWebhook{}, fmt.Errorf("webhook %q is empty", filePath)
	}
	compiled, err := bundleDefinition(source, filePath, "webhooks", importPolicy{
		blocked: []string{"sdk", "rules", "profiles", "jobs"},
		message: forbiddenWebhookImportMessage,
	})
	if err != nil {
		return compiledWebhook{}, err
	}
	name := parseDefinition(source, compiled, "webhook").name
	return compiledWebhook{
		File:     filePath,
		Name:     name,
		Source:   source,
		Compiled: compiled,
	}, nil
}

func forbiddenWebhookImportMessage(pkg string) string {
	return fmt.Sprintf(`webhooks cannot import %q; use "@threadify/webhooks" instead`, pkg)
}
