package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClientEntryPoint(t *testing.T) {
	t.Setenv("THREADIFY_CLI_CONFIG", t.TempDir()+"/missing.yaml")
	for _, args := range [][]string{nil, {"--help"}, {"-h"}, {"--version"}, {"version"}} {
		var output, stderr bytes.Buffer
		require.NoError(t, run(context.Background(), args, strings.NewReader(""), &output, &stderr))
		require.NotEmpty(t, output.String())
		require.Empty(t, stderr.String())
	}
	var out bytes.Buffer
	require.Error(t, run(context.Background(), []string{"serve", "--config", "config.yaml"}, strings.NewReader(""), &out, &out), "client must never start an Engine")
}
