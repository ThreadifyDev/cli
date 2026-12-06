package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
)

type workflowFolderSyncItem struct {
	File        string          `json:"file"`
	Name        string          `json:"name"`
	Action      string          `json:"action"`
	FromVersion int             `json:"fromVersion,omitempty"`
	ToVersion   int             `json:"toVersion"`
	Status      string          `json:"status"`
	Note        string          `json:"note,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	Error       string          `json:"error,omitempty"`
}

func (i workflowFolderSyncItem) pending() bool {
	return i.Action == syncNew || i.Action == syncUpdate || i.Action == syncPublish
}

func findWorkflowFiles(dir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", ".threadify":
				if path != dir {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".workflow.ts") {
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}

func (c client) planWorkflowFolderSync(ctx context.Context, files []string, publish, force bool) ([]workflowFolderSyncItem, error) {
	remote, err := c.workflowNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("list workflows on the Engine: %w", err)
	}
	onEngine := map[string]bool{}
	for _, name := range remote {
		onEngine[name] = true
	}
	lock, err := readWorkflowLock(workflowLockPath)
	if err != nil {
		return nil, err
	}
	status := "draft"
	if publish {
		status = "live"
	}
	seen := map[string]string{}
	items := make([]workflowFolderSyncItem, 0, len(files))
	for _, file := range files {
		compiled, err := compileWorkflowFile(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if compiled.Name == "" {
			return nil, fmt.Errorf("could not determine workflow name from %s", file)
		}
		if other, dup := seen[compiled.Name]; dup {
			return nil, fmt.Errorf("workflow %q is defined in both %s and %s", compiled.Name, other, file)
		}
		seen[compiled.Name] = file
		item := workflowFolderSyncItem{File: file, Name: compiled.Name, Status: status}
		if !onEngine[compiled.Name] {
			item.Action, item.ToVersion = syncNew, 1
			items = append(items, item)
			continue
		}
		latest, err := c.fetchWorkflowVersion(ctx, compiled.Name, 0, "")
		if err != nil {
			return nil, fmt.Errorf("load %s from the Engine: %w", compiled.Name, err)
		}
		item.FromVersion = latest.Workflow.LatestVersion
		hash := hashText(compiled.Source + "\x00" + compiled.Compiled)
		switch {
		case latest.Version.ContentHash == hash && publish && latest.Version.Status != "live":
			item.Action, item.ToVersion = syncPublish, latest.Workflow.LatestVersion
		case latest.Version.ContentHash == hash:
			item.Action, item.ToVersion, item.Status = syncUnchanged, latest.Workflow.LatestVersion, latest.Version.Status
		default:
			item.Action, item.ToVersion = syncUpdate, latest.Workflow.LatestVersion+1
			if entry, ok := lock.Workflows[compiled.Name]; ok && !force && entry.BaseVersion > 0 && entry.BaseVersion < latest.Workflow.LatestVersion {
				item.Action = syncConflict
				item.Note = fmt.Sprintf("Engine is at v%d, you last synced v%d", latest.Workflow.LatestVersion, entry.BaseVersion)
			}
		}
		items = append(items, item)
	}
	return items, nil
}

func printWorkflowFolderSyncPreview(out io.Writer, dir string, items []workflowFolderSyncItem) {
	fmt.Fprintf(out, "%d workflow%s in %s:\n", len(items), plural(len(items)), dir)
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, item := range items {
		var change string
		switch item.Action {
		case syncNew:
			change = fmt.Sprintf("new → v%d (%s)", item.ToVersion, item.Status)
		case syncUpdate:
			change = fmt.Sprintf("v%d → v%d (%s)", item.FromVersion, item.ToVersion, item.Status)
		case syncPublish:
			change = fmt.Sprintf("v%d → live", item.ToVersion)
		case syncUnchanged:
			change = fmt.Sprintf("v%d (%s)", item.ToVersion, item.Status)
		case syncConflict:
			change = fmt.Sprintf("v%d → v%d", item.FromVersion, item.ToVersion)
		}
		label := map[string]string{syncNew: "new", syncUpdate: "changed", syncPublish: "publish", syncUnchanged: "unchanged", syncConflict: "conflict"}[item.Action]
		line := fmt.Sprintf("  %s\t%s\t%s", item.Name, change, label)
		if item.Note != "" {
			line += ": " + item.Note
		}
		fmt.Fprintln(tw, line)
	}
	_ = tw.Flush()
}

func (c client) workflowSyncFolder(ctx context.Context, dir string, publish, yes, force, jsonOut bool, team string, in io.Reader, out io.Writer) error {
	files, err := findWorkflowFiles(dir)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no .workflow.ts files in %s", dir)
	}
	items, err := c.planWorkflowFolderSync(ctx, files, publish, force)
	if err != nil {
		return err
	}
	var pending, conflicts int
	for _, item := range items {
		if item.pending() {
			pending++
		}
		if item.Action == syncConflict {
			conflicts++
		}
	}
	if !jsonOut {
		printWorkflowFolderSyncPreview(out, dir, items)
	}
	if conflicts > 0 {
		if jsonOut {
			_ = encodeJSON(out, map[string]any{"workflows": items, "synced": 0})
		}
		return fmt.Errorf("%d workflow%s changed on the Engine since your last sync: run `threadify workflow pull <name>` and merge, or pass --force", conflicts, plural(conflicts))
	}
	if pending == 0 {
		if jsonOut {
			return encodeJSON(out, map[string]any{"workflows": items, "synced": 0})
		}
		fmt.Fprintln(out, "Everything is up to date.")
		return nil
	}
	if !yes {
		if jsonOut {
			return errors.New("add --y to confirm the sync when using --json")
		}
		verb := "Sync"
		if publish {
			verb = "Sync and publish"
		}
		fmt.Fprintf(out, "%s %d workflow%s? [y/N]: ", verb, pending, plural(pending))
		line, _ := bufio.NewReader(in).ReadString('\n')
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			return errors.New("sync cancelled")
		}
	}
	failed, synced := 0, 0
	for i := range items {
		item := &items[i]
		if !item.pending() {
			continue
		}
		var buf bytes.Buffer
		w := io.Writer(out)
		if jsonOut {
			w = &buf
		}
		if err := c.workflowSync(ctx, item.File, publish, force, jsonOut, team, w); err != nil {
			failed++
			item.Error = err.Error()
			if !jsonOut {
				fmt.Fprintf(out, "%s: %v\n", item.Name, err)
			}
			continue
		}
		synced++
		if jsonOut {
			item.Result = json.RawMessage(bytes.TrimSpace(buf.Bytes()))
		}
	}
	if jsonOut {
		if err := encodeJSON(out, map[string]any{"workflows": items, "synced": synced}); err != nil {
			return err
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d workflow%s failed to sync", failed, pending, plural(pending))
	}
	return nil
}
