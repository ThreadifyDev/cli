package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type diffPair struct {
	aLabel, bLabel   string
	aSource, bSource string
}

func defaultDir(dir, fallback string) string {
	if dir == "" {
		return fallback
	}
	return dir
}

func pathWithinDir(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func dirHasProjectMarker(dir string) bool {
	for _, marker := range []string{".threadify", ".git"} {
		if _, err := os.Stat(filepath.Join(dir, marker)); err == nil {
			return true
		}
	}
	return false
}

func findAncestorProjectDir(start, threadifySubdir string) (string, bool) {
	for current := start; ; current = filepath.Dir(current) {
		if dirHasProjectMarker(current) {
			return current, true
		}
		parent := filepath.Dir(current)
		if filepath.Base(current) == threadifySubdir && filepath.Base(parent) == "threadify" {
			return filepath.Dir(parent), true
		}
		if parent == current {
			return "", false
		}
	}
}

func editorProjectDir(targetDir, threadifySubdir string) (string, error) {
	start, err := filepath.Abs(targetDir)
	if err != nil {
		return "", err
	}
	if root, ok := findAncestorProjectDir(start, threadifySubdir); ok {
		return root, nil
	}
	if cwd, err := os.Getwd(); err == nil && pathWithinDir(cwd, start) {
		return cwd, nil
	}
	return start, nil
}

func resolveEditorSubdir(projectDir, targetDir string) (string, bool, error) {
	if targetDir == "" {
		return "", false, nil
	}
	project, err := filepath.Abs(projectDir)
	if err != nil {
		return "", false, err
	}
	dir, err := filepath.Abs(targetDir)
	if err != nil {
		return "", false, err
	}
	rel, err := filepath.Rel(project, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false, nil
	}
	return dir, true, nil
}

func dirHasOtherScriptFiles(dir, allowedSuffix string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasSuffix(name, allowedSuffix) {
			continue
		}
		switch filepath.Ext(name) {
		case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
			return true, nil
		}
	}
	return false, nil
}

func safePullTarget(dir, name, suffix string) (string, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return "", fmt.Errorf("unsafe remote name %q: must not be empty or contain path separators", name)
	}
	expectedFilename := name + suffix
	target := filepath.Join(dir, expectedFilename)
	if !pathWithinDir(dir, target) || filepath.Base(target) != expectedFilename {
		return "", fmt.Errorf("unsafe remote name %q: target path escapes %s", name, dir)
	}
	return target, nil
}

func editorRelPath(dir, target string) (string, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absDir, absTarget)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(rel), nil
}

func editorDirConfigPaths(dir, typesFile string) (string, string, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	absTypesFile, err := filepath.Abs(typesFile)
	if err != nil {
		return "", "", err
	}
	typesRel, err := filepath.Rel(absDir, absTypesFile)
	if err != nil {
		return "", "", err
	}
	typesDirRel, err := filepath.Rel(absDir, filepath.Join(filepath.Dir(absTypesFile), "types"))
	if err != nil {
		return "", "", err
	}
	return typesRel, typesDirRel, nil
}

func confirmFolderSync(noun string, pending int, publish, yes, jsonOut bool, in io.Reader, out io.Writer) error {
	if yes {
		return nil
	}
	if jsonOut {
		return errors.New("add --y to confirm the sync when using --json")
	}
	verb := "Sync"
	if publish {
		verb = "Sync and publish"
	}
	fmt.Fprintf(out, "%s %d %s%s? [y/N]: ", verb, pending, noun, plural(pending))
	line, _ := bufio.NewReader(in).ReadString('\n')
	if !strings.HasSuffix(line, "\n") {
		fmt.Fprintln(out)
	}
	if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
		return errors.New("sync cancelled; nothing was uploaded")
	}
	return nil
}

func confirmAction(prompt, cancelMsg string, yes, jsonOut bool, in io.Reader, out io.Writer) error {
	if yes {
		return nil
	}
	if jsonOut {
		return errors.New("add --yes to confirm when using --json")
	}
	fmt.Fprintf(out, "%s [y/N]: ", prompt)
	line, _ := bufio.NewReader(in).ReadString('\n')
	if !strings.HasSuffix(line, "\n") {
		fmt.Fprintln(out)
	}
	if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
		return errors.New(cancelMsg)
	}
	return nil
}

func isUUIDLike(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if s[i] != '-' {
				return false
			}
			continue
		}
		if !isHexChar(s[i]) {
			return false
		}
	}
	return true
}

func isHexChar(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func formatPermissionError(err error) error {
	if err == nil {
		return nil
	}
	var he *httpError
	if errors.As(err, &he) {
		return formatHTTPError(he)
	}
	var ge *graphQLError
	if errors.As(err, &ge) {
		if ge.Extensions.Status == 403 || strings.Contains(strings.ToLower(ge.Message), "insufficient permissions") {
			return fmt.Errorf("insufficient permissions: %s (sign in with an account that has this permission via `threadify login`)", ge.Message)
		}
	}
	return err
}

func formatHTTPError(he *httpError) error {
	var body struct {
		Error    string `json:"error"`
		Message  string `json:"message"`
		Required string `json:"required"`
	}
	_ = json.Unmarshal([]byte(he.Body), &body)
	if he.Status == 403 && body.Required != "" {
		return fmt.Errorf("insufficient permissions (requires %s): sign in with an account that has this permission (`threadify login`)", body.Required)
	}
	msg := firstNonEmpty(body.Message, body.Error)
	if msg == "" {
		return he
	}
	if he.Status == 403 {
		return fmt.Errorf("insufficient permissions: %s", msg)
	}
	return fmt.Errorf("Engine HTTP %d: %s", he.Status, msg)
}

func collectVisitedFlags(f *flag.FlagSet) map[string]bool {
	seen := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { seen[fl.Name] = true })
	return seen
}

func derefStrPtr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
