// Package skillbundle exposes the portable Threadify CLI Agent Skill embedded
// in every threadify-cli binary.
package skillbundle

import "embed"

// Files contains the complete threadify-cli skill directory.
//
//go:embed threadify-cli
var Files embed.FS
