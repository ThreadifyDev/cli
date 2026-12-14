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
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Folder sync actions, as shown in the preview.
const (
	syncNew       = "new"
	syncUpdate    = "update"
	syncPublish   = "publish"
	syncUnchanged = "unchanged"
	syncConflict  = "conflict"
)

// folderSyncItem is one rulebook file and what syncing it would do.
type folderSyncItem struct {
	File        string          `json:"file"`
	Name        string          `json:"name"`
	Action      string          `json:"action"`
	FromVersion int             `json:"fromVersion,omitempty"`
	ToVersion   int             `json:"toVersion"`
	Status      string          `json:"status"`
	Note        string          `json:"note,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	Error       string          `json:"error,omitempty"`
	imports     []string
}

func (i folderSyncItem) pending() bool {
	return i.Action == syncNew || i.Action == syncUpdate || i.Action == syncPublish
}

// findRulebookFiles lists every *.rulebook.ts under dir, in a stable order.
func findRulebookFiles(dir string) ([]string, error) {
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
		if strings.HasSuffix(d.Name(), ".rulebook.ts") {
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}

// planFolderSync compiles every rulebook and compares it with the Engine,
// using the same content hash the Engine uses, so the preview is exact.
func (c client) planFolderSync(ctx context.Context, files []string, publish, force bool) ([]folderSyncItem, error) {
	remote, err := c.rulebookNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("list rulebooks on the Engine: %w", err)
	}
	onEngine := map[string]bool{}
	for _, name := range remote {
		onEngine[name] = true
	}
	lock, err := readRulebookLock(rulebookLockPath)
	if err != nil {
		return nil, err
	}
	status := "draft"
	if publish {
		status = "live"
	}
	seen := map[string]string{}
	items := make([]folderSyncItem, 0, len(files))
	for _, file := range files {
		compiled, err := compileRulebookFile(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if compiled.Name == "" {
			return nil, fmt.Errorf("could not determine rulebook name from %s", file)
		}
		if other, dup := seen[compiled.Name]; dup {
			return nil, fmt.Errorf("rulebook %q is defined in both %s and %s", compiled.Name, other, file)
		}
		seen[compiled.Name] = file
		item := folderSyncItem{File: file, Name: compiled.Name, Status: status}
		for _, imp := range compiled.Imports {
			item.imports = append(item.imports, imp.Name)
		}
		if !onEngine[compiled.Name] {
			item.Action, item.ToVersion = syncNew, 1
			items = append(items, item)
			continue
		}
		latest, err := c.fetchRulebookVersion(ctx, compiled.Name, 0, "")
		if err != nil {
			return nil, fmt.Errorf("load %s from the Engine: %w", compiled.Name, err)
		}
		item.FromVersion = latest.Rulebook.LatestVersion
		hash := hashText(compiled.Source + "\x00" + compiled.Compiled)
		switch {
		case latest.Version.ContentHash == hash && publish && latest.Version.Status != "live":
			item.Action, item.ToVersion = syncPublish, latest.Rulebook.LatestVersion
		case latest.Version.ContentHash == hash:
			item.Action, item.ToVersion, item.Status = syncUnchanged, latest.Rulebook.LatestVersion, latest.Version.Status
		default:
			item.Action, item.ToVersion = syncUpdate, latest.Rulebook.LatestVersion+1
			// The Engine has a version this checkout hasn't seen: syncing would be rejected.
			if entry, ok := lock.Rulebooks[compiled.Name]; ok && !force && entry.BaseVersion > 0 && entry.BaseVersion < latest.Rulebook.LatestVersion {
				item.Action = syncConflict
				item.Note = fmt.Sprintf("Engine is at v%d, you last synced v%d", latest.Rulebook.LatestVersion, entry.BaseVersion)
			}
		}
		items = append(items, item)
	}
	return orderByImports(items), nil
}

// orderByImports syncs a rulebook before any rulebook in the same folder that imports it.
func orderByImports(items []folderSyncItem) []folderSyncItem {
	index := map[string]int{}
	for i, item := range items {
		index[item.Name] = i
	}
	done := make([]bool, len(items))
	visiting := make([]bool, len(items))
	ordered := make([]folderSyncItem, 0, len(items))
	var visit func(int)
	visit = func(i int) {
		if done[i] || visiting[i] { // a cycle keeps file order
			return
		}
		visiting[i] = true
		for _, name := range items[i].imports {
			if j, ok := index[name]; ok {
				visit(j)
			}
		}
		visiting[i] = false
		done[i] = true
		ordered = append(ordered, items[i])
	}
	for i := range items {
		visit(i)
	}
	return ordered
}

func printFolderSyncPreview(out io.Writer, dir, engine string, items []folderSyncItem) {
	rows := make([]syncPreviewRow, 0, len(items))
	for _, item := range items {
		rows = append(rows, syncPreviewRow{name: item.Name, action: item.Action, status: item.Status, note: item.Note, from: item.FromVersion, to: item.ToVersion})
	}
	printSyncPreview(out, "rulebook", dir, displayEngineURL(engine), rows)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// ruleSyncFolder syncs every changed rulebook in dir after one confirmation.
func (c client) ruleSyncFolder(ctx context.Context, dir string, publish, yes, force, jsonOut bool, team, failOn string, in io.Reader, out io.Writer) error {
	inFolderSync = true
	defer func() { inFolderSync = false }()
	files, err := findRulebookFiles(dir)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no .rulebook.ts files in %s", dir)
	}
	items, err := c.planFolderSync(ctx, files, publish, force)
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
		printFolderSyncPreview(out, dir, c.base, items)
	}
	if conflicts > 0 {
		if jsonOut {
			_ = encodeJSON(out, map[string]any{"rulebooks": items, "synced": 0})
		}
		return fmt.Errorf("%d rulebook%s changed on the Engine since your last sync: run `threadify rule pull <name>` and merge, or pass --force", conflicts, plural(conflicts))
	}
	if pending == 0 {
		if jsonOut {
			return encodeJSON(out, map[string]any{"rulebooks": items, "synced": 0})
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
		fmt.Fprintf(out, "%s %d rulebook%s? [y/N]: ", verb, pending, plural(pending))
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
		// The preview was the confirmation, so the per-file sync doesn't ask again.
		var buf bytes.Buffer
		w := io.Writer(out)
		if jsonOut {
			w = &buf
		}
		if !jsonOut {
			warnUnknownTriggeredJobs(ctx, &c, item.File, jsonOut, out)
		}
		if err := c.ruleSync(ctx, item.File, publish, true, force, jsonOut, team, failOn, strings.NewReader(""), w); err != nil {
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
		if err := encodeJSON(out, map[string]any{"rulebooks": items, "synced": synced}); err != nil {
			return err
		}
	}
	if !jsonOut && !publish && synced > 0 {
		nextStep(out, "make them live", "threadify rule sync "+shellArg(relPath(dir))+" --publish")
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d rulebook%s failed to sync", failed, pending, plural(pending))
	}
	return nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
