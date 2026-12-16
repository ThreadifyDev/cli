package cli

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	skillbundle "github.com/ThreadifyDev/cli/skills"
)

const bundledSkillRoot = "threadify-cli"

type skillInstallation struct {
	Agent  string `json:"agent"`
	Path   string `json:"path"`
	Status string `json:"status"`
}

type skillInstallResult struct {
	Skill         string              `json:"skill"`
	Scope         string              `json:"scope"`
	Installations []skillInstallation `json:"installations"`
}

var supportedSkillAgents = []string{"claude", "codex", "copilot", "cursor"}

func installBundledSkill(agent string, project, force bool) (skillInstallResult, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return skillInstallResult{}, fmt.Errorf("resolve home directory: %w", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return skillInstallResult{}, fmt.Errorf("resolve current directory: %w", err)
	}
	return installBundledSkillAt(agent, project, force, home, findProjectRoot(cwd))
}

func installBundledSkillAt(agent string, project, force bool, home, projectRoot string) (skillInstallResult, error) {
	agent = strings.ToLower(strings.TrimSpace(agent))
	agents := []string{agent}
	if agent == "all" {
		agents = supportedSkillAgents
	}
	if len(agents) == 0 || !isSupportedSkillAgent(agents[0]) {
		return skillInstallResult{}, fmt.Errorf("--agent must be one of all, claude, codex, copilot, or cursor")
	}

	scope := "user"
	if project {
		scope = "project"
	}
	result := skillInstallResult{Skill: bundledSkillRoot, Scope: scope}
	for _, targetAgent := range agents {
		target := skillTarget(targetAgent, project, home, projectRoot)
		status, err := installSkillDirectory(target, force)
		if err != nil {
			return skillInstallResult{}, fmt.Errorf("install for %s at %s: %w", targetAgent, target, err)
		}
		result.Installations = append(result.Installations, skillInstallation{Agent: targetAgent, Path: target, Status: status})
	}
	return result, nil
}

func isSupportedSkillAgent(agent string) bool {
	for _, candidate := range supportedSkillAgents {
		if agent == candidate {
			return true
		}
	}
	return false
}

func skillTarget(agent string, project bool, home, projectRoot string) string {
	var base string
	if project {
		base = map[string]string{
			"claude":  filepath.Join(projectRoot, ".claude", "skills"),
			"codex":   filepath.Join(projectRoot, ".agents", "skills"),
			"copilot": filepath.Join(projectRoot, ".github", "skills"),
			"cursor":  filepath.Join(projectRoot, ".cursor", "skills"),
		}[agent]
	} else {
		base = map[string]string{
			"claude":  filepath.Join(home, ".claude", "skills"),
			"codex":   codexSkillsRoot(home),
			"copilot": filepath.Join(home, ".copilot", "skills"),
			"cursor":  filepath.Join(home, ".cursor", "skills"),
		}[agent]
	}
	return filepath.Join(base, bundledSkillRoot)
}

func codexSkillsRoot(home string) string {
	if root := os.Getenv("CODEX_HOME"); root != "" {
		return filepath.Join(root, "skills")
	}
	return filepath.Join(home, ".codex", "skills")
}

func findProjectRoot(start string) string {
	current := start
	for {
		if _, err := os.Stat(filepath.Join(current, ".git")); err == nil {
			return current
		}
		parent := filepath.Dir(current)
		if parent == current {
			return start
		}
		current = parent
	}
}

func installSkillDirectory(target string, force bool) (string, error) {
	match, exists, err := installedSkillMatches(target)
	if err != nil {
		return "", err
	}
	if match {
		return "unchanged", nil
	}
	if exists && !force {
		return "", fmt.Errorf("an existing skill differs; inspect it or rerun with --force")
	}
	temporary, err := skillStageBundled(filepath.Dir(target))
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temporary)
	return skillSwapDirectory(temporary, target, exists)
}

func skillStageBundled(parentDir string) (string, error) {
	if err := os.MkdirAll(parentDir, 0755); err != nil {
		return "", err
	}
	temporary, err := os.MkdirTemp(parentDir, ".threadify-cli-skill-*")
	if err != nil {
		return "", err
	}
	if err = copyBundledSkill(temporary); err != nil {
		_ = os.RemoveAll(temporary)
		return "", err
	}
	return temporary, nil
}

func skillBackupExisting(target string) (string, error) {
	backup, err := os.MkdirTemp(filepath.Dir(target), ".threadify-cli-skill-backup-*")
	if err != nil {
		return "", err
	}
	if err = os.Remove(backup); err != nil {
		return "", err
	}
	if err = os.Rename(target, backup); err != nil {
		return "", err
	}
	return backup, nil
}

func skillSwapDirectory(temporary, target string, exists bool) (string, error) {
	backup := ""
	if exists {
		var err error
		backup, err = skillBackupExisting(target)
		if err != nil {
			return "", err
		}
	}
	if err := os.Rename(temporary, target); err != nil {
		if backup != "" {
			_ = os.Rename(backup, target)
		}
		return "", err
	}
	if backup != "" {
		_ = os.RemoveAll(backup)
	}
	if exists {
		return "replaced", nil
	}
	return "installed", nil
}

func copyBundledSkill(target string) error {
	return fs.WalkDir(skillbundle.Files, bundledSkillRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(bundledSkillRoot, path)
		if err != nil || relative == "." {
			return err
		}
		destination := filepath.Join(target, filepath.FromSlash(relative))
		if entry.IsDir() {
			return os.MkdirAll(destination, 0755)
		}
		data, err := skillbundle.Files.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(destination, data, 0644)
	})
}

func installedSkillMatches(target string) (match, exists bool, err error) {
	info, err := os.Stat(target)
	if os.IsNotExist(err) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if !info.IsDir() {
		return false, true, nil
	}
	paths, err := skillBundledFilePaths()
	if err != nil {
		return false, true, err
	}
	for _, path := range paths {
		ok, err := skillFileMatches(target, path)
		if err != nil {
			return false, true, err
		}
		if !ok {
			return false, true, nil
		}
	}
	return true, true, nil
}

func skillBundledFilePaths() ([]string, error) {
	var paths []string
	err := fs.WalkDir(skillbundle.Files, bundledSkillRoot, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !entry.IsDir() {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	return paths, nil
}

func skillFileMatches(target, path string) (bool, error) {
	relative, err := filepath.Rel(bundledSkillRoot, path)
	if err != nil {
		return false, err
	}
	want, err := skillbundle.Files.ReadFile(path)
	if err != nil {
		return false, err
	}
	got, err := os.ReadFile(filepath.Join(target, filepath.FromSlash(relative)))
	if err != nil || string(got) != string(want) {
		return false, nil
	}
	return true, nil
}
