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
	remote, err := c.jobNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("list jobs on the Engine: %w", err)
	}
	onEngine := map[string]bool{}
	for _, name := range remote {
		onEngine[name] = true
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
		compiled, err := compileJobFile(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if compiled.Name == "" {
			return nil, fmt.Errorf("could not determine job name from %s", file)
		}
		if other, dup := seen[compiled.Name]; dup {
			return nil, fmt.Errorf("job %q is defined in both %s and %s", compiled.Name, other, file)
		}
		seen[compiled.Name] = file
		item := jobFolderSyncItem{File: file, Name: compiled.Name, Status: status}
		if !onEngine[compiled.Name] {
			item.Action, item.ToVersion = syncNew, 1
			items = append(items, item)
			continue
		}
		latest, err := c.fetchJobVersion(ctx, compiled.Name, 0, "")
		if err != nil {
			return nil, fmt.Errorf("load %s from the Engine: %w", compiled.Name, err)
		}
		item.FromVersion = latest.Job.LatestVersion
		hash := hashText(compiled.Source + "\x00" + compiled.Compiled)
		switch {
		case latest.Version.ContentHash == hash && publish && latest.Version.Status != "live":
			item.Action, item.ToVersion = syncPublish, latest.Job.LatestVersion
		case latest.Version.ContentHash == hash:
			item.Action, item.ToVersion, item.Status = syncUnchanged, latest.Job.LatestVersion, latest.Version.Status
		default:
			item.Action, item.ToVersion = syncUpdate, latest.Job.LatestVersion+1
			if entry, ok := lock.Jobs[compiled.Name]; ok && !force && entry.BaseVersion > 0 && entry.BaseVersion < latest.Job.LatestVersion {
				item.Action = syncConflict
				item.Note = fmt.Sprintf("Engine is at v%d, you last synced v%d", latest.Job.LatestVersion, entry.BaseVersion)
			}
		}
		items = append(items, item)
	}
	return items, nil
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
		printJobFolderSyncPreview(out, dir, items)
	}
	if conflicts > 0 {
		if jsonOut {
			_ = encodeJSON(out, map[string]any{"jobs": items, "synced": 0})
		}
		return fmt.Errorf("%d job%s changed on the Engine since your last sync: run `threadify job pull <name>` and merge, or pass --force", conflicts, plural(conflicts))
	}
	if pending == 0 {
		if jsonOut {
			return encodeJSON(out, map[string]any{"jobs": items, "synced": 0})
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
		fmt.Fprintf(out, "%s %d job%s? [y/N]: ", verb, pending, plural(pending))
		line, _ := bufio.NewReader(in).ReadString('\n')
		if !strings.HasSuffix(line, "\n") {
			fmt.Fprintln(out)
		}
		if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
			return errors.New("sync cancelled; nothing was uploaded")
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
		if err := c.jobSync(ctx, item.File, publish, force, jsonOut, team, w); err != nil {
			failed++
			item.Error = err.Error()
			if !jsonOut {
				fmt.Fprintf(out, "Failed %s: %s\n", item.Name, errorText(err))
			}
			continue
		}
		synced++
		if jsonOut {
			item.Result = json.RawMessage(bytes.TrimSpace(buf.Bytes()))
		}
	}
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
