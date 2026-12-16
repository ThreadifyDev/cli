package cli

import (
	"fmt"
	"path/filepath"
	"strings"

	esbuild "github.com/evanw/esbuild/pkg/api"
)

// Bundle each definition once. Its JavaScript is also the input to the
// metadata parser, so previews and sync inspect the same code.
func bundleDefinition(source, filePath, sdk string, imports importPolicy) (string, error) {
	opts := defBuildOptions(source, filePath, sdk, imports)
	res := esbuild.Build(opts)
	if len(res.Errors) > 0 {
		return "", defFormatBuildErrors(filePath, res.Errors)
	}
	if len(res.OutputFiles) == 0 {
		return "", fmt.Errorf("compile %s: esbuild produced no output", filePath)
	}
	if opts.Metafile {
		if err := imports.checkMetafile(res.Metafile); err != nil {
			return "", fmt.Errorf("compile %s: %w", relPath(filePath), err)
		}
	}
	return string(res.OutputFiles[0].Contents), nil
}

func defBuildOptions(source, filePath, sdk string, imports importPolicy) esbuild.BuildOptions {
	opts := esbuild.BuildOptions{
		Stdin:    &esbuild.StdinOptions{Contents: source, Sourcefile: filePath, Loader: esbuild.LoaderTS},
		Bundle:   true,
		Write:    false,
		Format:   esbuild.FormatCommonJS,
		Target:   esbuild.ES2020,
		Platform: esbuild.PlatformNeutral,
		External: []string{"@threadify/" + sdk},
	}
	if filePath != "" && filePath != "-" {
		if abs, err := filepath.Abs(filePath); err == nil {
			opts.Stdin.Sourcefile = abs
			opts.Stdin.ResolveDir = filepath.Dir(abs)
		}
	}
	// Keep restricted packages external so esbuild reports their original
	// module paths without reading or bundling their implementations.
	opts.Metafile = len(imports.blocked) != 0
	for _, pkg := range imports.blocked {
		opts.External = append(opts.External, "@threadify/"+pkg)
	}
	return opts
}

func defFormatBuildErrors(filePath string, errs []esbuild.Message) error {
	var msgs []string
	for _, e := range errs {
		if e.Location != nil {
			msgs = append(msgs, fmt.Sprintf("  line %d, column %d: %s", e.Location.Line, e.Location.Column, e.Text))
		} else {
			msgs = append(msgs, e.Text)
		}
	}
	return fmt.Errorf("couldn't compile %s\n%s", relPath(filePath), strings.Join(msgs, "\n"))
}
