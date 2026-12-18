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

const legacyBundledSkillRoot = "threadify-cli"

type skillInstallation struct {
	Agent  string `json:"agent"`
	Skill  string `json:"skill"`
	Path   string `json:"path"`
	Status string `json:"status"`
}

type skillInstallResult struct {
	Skill         string              `json:"skill"`
	Skills        []string            `json:"skills"`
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
	agents, err := resolveSkillAgents(agent)
	if err != nil {
		return skillInstallResult{}, err
	}
	skillNames := skillbundle.SkillNames()
	if len(skillNames) == 0 {
		return skillInstallResult{}, fmt.Errorf("no bundled skills available")
	}

	scope := "user"
	if project {
		scope = "project"
	}
	result := skillInstallResult{Skill: "threadify", Skills: skillNames, Scope: scope}
	for _, targetAgent := range agents {
		base := skillBaseDir(targetAgent, project, home, projectRoot)
		items, err := installSkillsForAgent(targetAgent, base, skillNames, force)
		if err != nil {
			return skillInstallResult{}, err
		}
		result.Installations = append(result.Installations, items...)
	}
	return result, nil
}

func resolveSkillAgents(agent string) ([]string, error) {
	agent = strings.ToLower(strings.TrimSpace(agent))
	if agent == "all" {
		return supportedSkillAgents, nil
	}
	if !isSupportedSkillAgent(agent) {
		return nil, fmt.Errorf("--agent must be one of all, claude, codex, copilot, or cursor")
	}
	return []string{agent}, nil
}

func installSkillsForAgent(targetAgent, base string, skillNames []string, force bool) ([]skillInstallation, error) {
	items := make([]skillInstallation, 0, len(skillNames))
	for _, skillName := range skillNames {
		target := filepath.Join(base, skillName)
		status, err := installSkillDirectory(skillName, target, force)
		if err != nil {
			return nil, fmt.Errorf("install %s for %s at %s: %w", skillName, targetAgent, target, err)
		}
		items = append(items, skillInstallation{
			Agent:  targetAgent,
			Skill:  skillName,
			Path:   target,
			Status: status,
		})
	}
	return items, nil
}

func isSupportedSkillAgent(agent string) bool {
	for _, candidate := range supportedSkillAgents {
		if agent == candidate {
			return true
		}
	}
	return false
}

func skillBaseDir(agent string, project bool, home, projectRoot string) string {
	if project {
		return map[string]string{
			"claude":  filepath.Join(projectRoot, ".claude", "skills"),
			"codex":   filepath.Join(projectRoot, ".agents", "skills"),
			"copilot": filepath.Join(projectRoot, ".github", "skills"),
			"cursor":  filepath.Join(projectRoot, ".cursor", "skills"),
		}[agent]
	}
	return map[string]string{
		"claude":  filepath.Join(home, ".claude", "skills"),
		"codex":   codexSkillsRoot(home),
		"copilot": filepath.Join(home, ".copilot", "skills"),
		"cursor":  filepath.Join(home, ".cursor", "skills"),
	}[agent]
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

func installSkillDirectory(skillName, target string, force bool) (string, error) {
	match, exists, err := installedSkillMatches(skillName, target)
	if err != nil {
		return "", err
	}
	if match {
		return "unchanged", nil
	}
	if exists && !force {
		return "", fmt.Errorf("an existing skill differs; inspect it or rerun with --force")
	}
	temporary, err := skillStageBundled(skillName, filepath.Dir(target))
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temporary)
	return skillSwapDirectory(temporary, target, exists)
}

func skillStageBundled(skillName, parentDir string) (string, error) {
	if err := os.MkdirAll(parentDir, 0755); err != nil {
		return "", err
	}
	temporary, err := os.MkdirTemp(parentDir, ".threadify-skill-*")
	if err != nil {
		return "", err
	}
	if err = copyBundledSkill(skillName, temporary); err != nil {
		_ = os.RemoveAll(temporary)
		return "", err
	}
	return temporary, nil
}

func skillBackupExisting(target string) (string, error) {
	backup, err := os.MkdirTemp(filepath.Dir(target), ".threadify-skill-backup-*")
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

func copyBundledSkill(skillName, target string) error {
	return fs.WalkDir(skillbundle.Files, skillName, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(skillName, path)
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

func installedSkillMatches(skillName, target string) (match, exists bool, err error) {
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
	paths, err := skillBundledFilePaths(skillName)
	if err != nil {
		return false, true, err
	}
	for _, path := range paths {
		ok, err := skillFileMatches(skillName, target, path)
		if err != nil {
			return false, true, err
		}
		if !ok {
			return false, true, nil
		}
	}
	return true, true, nil
}

func skillBundledFilePaths(skillName string) ([]string, error) {
	var paths []string
	err := fs.WalkDir(skillbundle.Files, skillName, func(path string, entry fs.DirEntry, walkErr error) error {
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

func skillFileMatches(skillName, target, path string) (bool, error) {
	relative, err := filepath.Rel(skillName, path)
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
