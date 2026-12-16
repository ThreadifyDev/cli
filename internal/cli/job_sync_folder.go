package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
)

type jobFolderSyncItem struct {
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

func (i jobFolderSyncItem) pending() bool {
	return i.Action == syncNew || i.Action == syncUpdate || i.Action == syncPublish
}

func findJobFiles(dir string) ([]string, error) {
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
		if strings.HasSuffix(d.Name(), ".job.ts") {
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}

func (c client) planJobFolderSync(ctx context.Context, files []string, publish, force bool) ([]jobFolderSyncItem, error) {
	onEngine, err := c.jobRemoteNameSet(ctx)
	if err != nil {
		return nil, err
	}
	lock, err := readJobLock(jobLockPath)
	if err != nil {
		return nil, err
	}
	status := "draft"
	if publish {
		status = "live"
	}
	seen := map[string]string{}
	items := make([]jobFolderSyncItem, 0, len(files))
	for _, file := range files {
		item, err := c.jobPlanSingleFile(ctx, file, status, onEngine, lock, seen, publish, force)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func (c client) jobRemoteNameSet(ctx context.Context) (map[string]bool, error) {
	remote, err := c.jobNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("list jobs on the Engine: %w", err)
	}
	onEngine := map[string]bool{}
	for _, name := range remote {
		onEngine[name] = true
	}
	return onEngine, nil
}

func (c client) jobPlanSingleFile(ctx context.Context, file, status string, onEngine map[string]bool, lock jobLockFile, seen map[string]string, publish, force bool) (jobFolderSyncItem, error) {
	compiled, err := compileJobFile(file)
	if err != nil {
		return jobFolderSyncItem{}, fmt.Errorf("%s: %w", file, err)
	}
	if compiled.Name == "" {
		return jobFolderSyncItem{}, fmt.Errorf("could not determine job name from %s", file)
	}
	if other, dup := seen[compiled.Name]; dup {
		return jobFolderSyncItem{}, fmt.Errorf("job %q is defined in both %s and %s", compiled.Name, other, file)
	}
	seen[compiled.Name] = file
	item := jobFolderSyncItem{File: file, Name: compiled.Name, Status: status}
	if !onEngine[compiled.Name] {
		item.Action, item.ToVersion = syncNew, 1
		return item, nil
	}
	latest, err := c.fetchJobVersion(ctx, compiled.Name, 0, "")
	if err != nil {
		return jobFolderSyncItem{}, fmt.Errorf("load %s from the Engine: %w", compiled.Name, err)
	}
	jobClassifyRemoteSync(compiled, latest, lock, publish, force, &item)
	return item, nil
}

func jobClassifyRemoteSync(compiled compiledJob, latest jobDetailDTO, lock jobLockFile, publish, force bool, item *jobFolderSyncItem) {
	item.FromVersion = latest.Job.LatestVersion
	hash := hashText(compiled.Source + "\x00" + compiled.Compiled)
	switch {
	case latest.Version.ContentHash == hash && publish && latest.Version.Status != "live":
		item.Action, item.ToVersion = syncPublish, latest.Job.LatestVersion
	case latest.Version.ContentHash == hash:
		item.Action, item.ToVersion, item.Status = syncUnchanged, latest.Job.LatestVersion, latest.Version.Status
	default:
		item.Action, item.ToVersion = syncUpdate, latest.Job.LatestVersion+1
		if baseVer, conflict := jobHasSyncConflict(lock, compiled.Name, latest.Job.LatestVersion, force); conflict {
			item.Action = syncConflict
			item.Note = fmt.Sprintf("Engine is at v%d, you last synced v%d", latest.Job.LatestVersion, baseVer)
		}
	}
}

func jobHasSyncConflict(lock jobLockFile, name string, latestVersion int, force bool) (int, bool) {
	if force {
		return 0, false
	}
	entry, ok := lock.Jobs[name]
	if !ok || entry.BaseVersion <= 0 || entry.BaseVersion >= latestVersion {
		return 0, false
	}
	return entry.BaseVersion, true
}

func printJobFolderSyncPreview(out io.Writer, dir string, items []jobFolderSyncItem) {
	rows := make([]syncPreviewRow, 0, len(items))
	for _, item := range items {
		rows = append(rows, syncPreviewRow{name: item.Name, action: item.Action, status: item.Status, note: item.Note, from: item.FromVersion, to: item.ToVersion})
	}
	printSyncPreview(out, "job", dir, "", rows)
}

func (c client) jobSyncFolder(ctx context.Context, dir string, publish, yes, force, jsonOut bool, team string, in io.Reader, out io.Writer) error {
	inFolderSync = true
	defer func() { inFolderSync = false }()
	files, err := findJobFiles(dir)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no .job.ts files in %s", dir)
	}
	items, err := c.planJobFolderSync(ctx, files, publish, force)
	if err != nil {
		return err
	}
	pending, conflicts := jobCountSyncItems(items)
	if !jsonOut {
		printJobFolderSyncPreview(out, dir, items)
	}
	if done, err := jobCheckFolderSyncPreconditions(items, pending, conflicts, jsonOut, out); done || err != nil {
		return err
	}
	if err := confirmFolderSync("job", pending, publish, yes, jsonOut, in, out); err != nil {
		return err
	}
	synced, failed := c.jobExecuteFolderSync(ctx, items, publish, force, jsonOut, team, out)
	return jobFinishFolderSync(dir, items, synced, failed, pending, publish, jsonOut, out)
}

func jobCountSyncItems(items []jobFolderSyncItem) (pending, conflicts int) {
	for _, item := range items {
		if item.pending() {
			pending++
		}
		if item.Action == syncConflict {
			conflicts++
		}
	}
	return pending, conflicts
}

func jobCheckFolderSyncPreconditions(items []jobFolderSyncItem, pending, conflicts int, jsonOut bool, out io.Writer) (bool, error) {
	if conflicts > 0 {
		if jsonOut {
			_ = encodeJSON(out, map[string]any{"jobs": items, "synced": 0})
		}
		return true, fmt.Errorf("%d job%s changed on the Engine since your last sync: run `threadify job pull <name>` and merge, or pass --force", conflicts, plural(conflicts))
	}
	if pending == 0 {
		if jsonOut {
			return true, encodeJSON(out, map[string]any{"jobs": items, "synced": 0})
		}
		fmt.Fprintln(out, "Everything is up to date.")
		return true, nil
	}
	return false, nil
}

func (c client) jobExecuteFolderSync(ctx context.Context, items []jobFolderSyncItem, publish, force, jsonOut bool, team string, out io.Writer) (synced, failed int) {
	for i := range items {
		item := &items[i]
		if !item.pending() {
			continue
		}
		if c.jobSyncFolderItem(ctx, item, publish, force, jsonOut, team, out) {
			synced++
		} else {
			failed++
		}
	}
	return synced, failed
}

func (c client) jobSyncFolderItem(ctx context.Context, item *jobFolderSyncItem, publish, force, jsonOut bool, team string, out io.Writer) bool {
	var buf bytes.Buffer
	w := out
	if jsonOut {
		w = &buf
	}
	if err := c.jobSync(ctx, item.File, publish, force, jsonOut, team, w); err != nil {
		item.Error = err.Error()
		if !jsonOut {
			fmt.Fprintf(out, "Failed %s: %s\n", item.Name, errorText(err))
		}
		return false
	}
	if jsonOut {
		item.Result = json.RawMessage(bytes.TrimSpace(buf.Bytes()))
	}
	return true
}

func jobFinishFolderSync(dir string, items []jobFolderSyncItem, synced, failed, pending int, publish, jsonOut bool, out io.Writer) error {
	if jsonOut {
		if err := encodeJSON(out, map[string]any{"jobs": items, "synced": synced}); err != nil {
			return err
		}
	}
	if !jsonOut && !publish && synced > 0 {
		nextStep(out, "make them live", "threadify job sync "+shellArg(relPath(dir))+" --publish")
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d job%s failed to sync", failed, pending, plural(pending))
	}
	return nil
}
