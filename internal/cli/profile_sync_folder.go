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

// profileFolderSyncItem is one .profile.ts file and what syncing it would do.
type profileFolderSyncItem struct {
	File        string          `json:"file"`
	Slug        string          `json:"slug"`
	Action      string          `json:"action"`
	FromVersion int             `json:"fromVersion,omitempty"`
	ToVersion   int             `json:"toVersion"`
	Status      string          `json:"status"`
	Note        string          `json:"note,omitempty"`
	Result      json.RawMessage `json:"result,omitempty"`
	Error       string          `json:"error,omitempty"`
}

func (i profileFolderSyncItem) pending() bool {
	return i.Action == syncNew || i.Action == syncUpdate || i.Action == syncPublish
}

// findProfileFiles lists every *.profile.ts under dir, in a stable order.
func findProfileFiles(dir string) ([]string, error) {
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
		if strings.HasSuffix(d.Name(), ".profile.ts") {
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}

func profileHasLockConflict(lock profileLockFile, slug string, latestVersion int, force bool) (int, bool) {
	entry, ok := lock.Profiles[slug]
	if ok && !force && entry.BaseVersion > 0 && entry.BaseVersion < latestVersion {
		return entry.BaseVersion, true
	}
	return 0, false
}

func profileClassifyFolderSyncItem(file, status string, compiled compiledProfile, latest profileDetailDTO, publish, force bool, lock profileLockFile) profileFolderSyncItem {
	item := profileFolderSyncItem{
		File:        file,
		Slug:        compiled.Slug,
		Status:      status,
		FromVersion: latest.Profile.LatestVersion,
	}
	hash := hashText(compiled.Source + "\x00" + compiled.Compiled)
	switch {
	case latest.Version.ContentHash == hash && publish && latest.Version.Status != "live":
		item.Action, item.ToVersion = syncPublish, latest.Profile.LatestVersion
	case latest.Version.ContentHash == hash:
		item.Action, item.ToVersion, item.Status = syncUnchanged, latest.Profile.LatestVersion, latest.Version.Status
	default:
		item.Action, item.ToVersion = syncUpdate, latest.Profile.LatestVersion+1
		if baseVer, conflict := profileHasLockConflict(lock, compiled.Slug, latest.Profile.LatestVersion, force); conflict {
			item.Action = syncConflict
			item.Note = fmt.Sprintf("Engine is at v%d, you last synced v%d", latest.Profile.LatestVersion, baseVer)
		}
	}
	return item
}

func (c client) profilePlanOneFile(ctx context.Context, file, status string, publish, force bool, onEngine map[string]bool, lock profileLockFile, seen map[string]string) (profileFolderSyncItem, error) {
	compiled, err := compileProfileFile(file)
	if err != nil {
		return profileFolderSyncItem{}, fmt.Errorf("%s: %w", file, err)
	}
	if compiled.Slug == "" {
		return profileFolderSyncItem{}, fmt.Errorf("could not determine profile slug from %s", file)
	}
	if other, dup := seen[compiled.Slug]; dup {
		return profileFolderSyncItem{}, fmt.Errorf("profile %q is defined in both %s and %s", compiled.Slug, other, file)
	}
	seen[compiled.Slug] = file
	if !onEngine[compiled.Slug] {
		return profileFolderSyncItem{File: file, Slug: compiled.Slug, Status: status, Action: syncNew, ToVersion: 1}, nil
	}
	latest, err := c.profileDefinition(ctx, compiled.Slug, 0, "")
	if err != nil {
		return profileFolderSyncItem{}, fmt.Errorf("load %s from the Engine: %w", compiled.Slug, err)
	}
	return profileClassifyFolderSyncItem(file, status, compiled, latest, publish, force, lock), nil
}

// planProfileFolderSync compiles every profile and compares it with the Engine,
// using the same content hash the Engine uses so the preview is exact.
func (c client) planProfileFolderSync(ctx context.Context, files []string, publish, force bool) ([]profileFolderSyncItem, error) {
	remote, err := c.profileSlugs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list profiles on the Engine: %w", err)
	}
	onEngine := map[string]bool{}
	for _, slug := range remote {
		onEngine[slug] = true
	}
	lock, err := readProfileLock(profileLockPath)
	if err != nil {
		return nil, err
	}
	status := "draft"
	if publish {
		status = "live"
	}
	seen := map[string]string{}
	items := make([]profileFolderSyncItem, 0, len(files))
	for _, file := range files {
		item, err := c.profilePlanOneFile(ctx, file, status, publish, force, onEngine, lock, seen)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func printProfileFolderSyncPreview(out io.Writer, dir string, items []profileFolderSyncItem) {
	rows := make([]syncPreviewRow, 0, len(items))
	for _, item := range items {
		rows = append(rows, syncPreviewRow{name: item.Slug, action: item.Action, status: item.Status, note: item.Note, from: item.FromVersion, to: item.ToVersion})
	}
	printSyncPreview(out, "profile", dir, "", rows)
}

func profileCountFolderSyncItems(items []profileFolderSyncItem) (pending, conflicts int) {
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

func profileCheckFolderSyncPreconditions(items []profileFolderSyncItem, pending, conflicts int, jsonOut bool, out io.Writer) (bool, error) {
	if conflicts > 0 {
		if jsonOut {
			_ = encodeJSON(out, map[string]any{"profiles": items, "synced": 0})
		}
		return true, fmt.Errorf("%d profile%s changed on the Engine since your last sync: run `threadify profile pull <slug>` and merge, or pass --force", conflicts, plural(conflicts))
	}
	if pending == 0 {
		if jsonOut {
			return true, encodeJSON(out, map[string]any{"profiles": items, "synced": 0})
		}
		fmt.Fprintln(out, "Everything is up to date.")
		return true, nil
	}
	return false, nil
}

func (c client) profileExecuteFolderSync(ctx context.Context, items []profileFolderSyncItem, publish, force, jsonOut bool, team string, out io.Writer) (synced, failed int) {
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
		if err := c.profileSync(ctx, item.File, publish, force, jsonOut, team, w); err != nil {
			failed++
			item.Error = err.Error()
			if !jsonOut {
				fmt.Fprintf(out, "Failed %s: %s\n", item.Slug, errorText(err))
			}
			continue
		}
		synced++
		if jsonOut {
			item.Result = json.RawMessage(bytes.TrimSpace(buf.Bytes()))
		}
	}
	return synced, failed
}

func profileWriteFolderSyncResult(out io.Writer, dir string, items []profileFolderSyncItem, synced, failed, pending int, publish, jsonOut bool) error {
	if jsonOut {
		if err := encodeJSON(out, map[string]any{"profiles": items, "synced": synced}); err != nil {
			return err
		}
	}
	if !jsonOut && !publish && synced > 0 {
		nextStep(out, "make them live", "threadify profile sync "+shellArg(relPath(dir))+" --publish")
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d profile%s failed to sync", failed, pending, plural(pending))
	}
	return nil
}

// profileSyncFolder syncs every changed profile in dir after one confirmation.
func (c client) profileSyncFolder(ctx context.Context, dir string, publish, yes, force, jsonOut bool, team string, in io.Reader, out io.Writer) error {
	inFolderSync = true
	defer func() { inFolderSync = false }()
	files, err := findProfileFiles(dir)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no .profile.ts files in %s", dir)
	}
	items, err := c.planProfileFolderSync(ctx, files, publish, force)
	if err != nil {
		return err
	}
	pending, conflicts := profileCountFolderSyncItems(items)
	if !jsonOut {
		printProfileFolderSyncPreview(out, dir, items)
	}
	if done, err := profileCheckFolderSyncPreconditions(items, pending, conflicts, jsonOut, out); err != nil || done {
		return err
	}
	if err := confirmFolderSync("profile", pending, publish, yes, jsonOut, in, out); err != nil {
		return err
	}
	synced, failed := c.profileExecuteFolderSync(ctx, items, publish, force, jsonOut, team, out)
	return profileWriteFolderSyncResult(out, dir, items, synced, failed, pending, publish, jsonOut)
}
