package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

var scaffoldName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// ruleInit is deliberately local: an empty scaffold can be edited before the
// user connects to an Engine, which requires at least one rule or import.
func ruleInit(name, dir string, jsonOut bool, out io.Writer) error {
	if !scaffoldName.MatchString(name) {
		return fmt.Errorf("use a rulebook name starting with a letter or number and containing only letters, numbers, underscores or hyphens")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	target := filepath.Join(dir, name+".rulebook.ts")
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if os.IsExist(err) {
		return fmt.Errorf("%s already exists; choose another name or edit the existing file", target)
	}
	if err != nil {
		return err
	}
	source := fmt.Sprintf(`import { rulebook, buildRule } from "@threadify/rules";

export default rulebook(%q, [
  // Add at least one rule or import before syncing to the Engine.
]);

// Copy this check into the array above, then uncomment and adapt it:
// buildRule("Require a reference", {
//   on: "submit",
//   check({ step, violate }) {
//     if (!String(step?.context.reference ?? "").trim()) {
//       violate("A reference is required");
//     }
//   },
// }),
`, name)
	_, writeErr := io.WriteString(file, source)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if jsonOut {
		return encodeJSON(out, map[string]any{"name": name, "file": target, "created": true})
	}
	fmt.Fprintf(out, "Created %s (local only).\n", target)
	fmt.Fprintln(out, "Add at least one rule or import before syncing; copy the commented example into the rules array to get started.")
	fmt.Fprintln(out, "Sign in with `threadify login` before uploading. Missing editor types are installed automatically when connected.")
	fmt.Fprintf(out, "Upload a draft with: threadify rule sync %q\n", target)
	return nil
}
