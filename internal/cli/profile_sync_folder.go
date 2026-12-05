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
		compiled, err := compileProfileFile(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if compiled.Slug == "" {
			return nil, fmt.Errorf("could not determine profile slug from %s", file)
		}
		if other, dup := seen[compiled.Slug]; dup {
			return nil, fmt.Errorf("profile %q is defined in both %s and %s", compiled.Slug, other, file)
		}
		seen[compiled.Slug] = file
		item := profileFolderSyncItem{File: file, Slug: compiled.Slug, Status: status}
		if !onEngine[compiled.Slug] {
			item.Action, item.ToVersion = syncNew, 1
			items = append(items, item)
			continue
		}
		latest, err := c.profileDefinition(ctx, compiled.Slug, 0, "")
		if err != nil {
			return nil, fmt.Errorf("load %s from the Engine: %w", compiled.Slug, err)
		}
		item.FromVersion = latest.Profile.LatestVersion
		hash := hashText(compiled.Source + "\x00" + compiled.Compiled)
		switch {
		case latest.Version.ContentHash == hash && publish && latest.Version.Status != "live":
			item.Action, item.ToVersion = syncPublish, latest.Profile.LatestVersion
		case latest.Version.ContentHash == hash:
			item.Action, item.ToVersion, item.Status = syncUnchanged, latest.Profile.LatestVersion, latest.Version.Status
		default:
			item.Action, item.ToVersion = syncUpdate, latest.Profile.LatestVersion+1
			if entry, ok := lock.Profiles[compiled.Slug]; ok && !force && entry.BaseVersion > 0 && entry.BaseVersion < latest.Profile.LatestVersion {
				item.Action = syncConflict
				item.Note = fmt.Sprintf("Engine is at v%d, you last synced v%d", latest.Profile.LatestVersion, entry.BaseVersion)
			}
		}
		items = append(items, item)
	}
	return items, nil
}

func printProfileFolderSyncPreview(out io.Writer, dir string, items []profileFolderSyncItem) {
	fmt.Fprintf(out, "%d profile%s in %s:\n", len(items), plural(len(items)), dir)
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
		line := fmt.Sprintf("  %s\t%s\t%s", item.Slug, change, label)
		if item.Note != "" {
			line += ": " + item.Note
		}
		fmt.Fprintln(tw, line)
	}
	_ = tw.Flush()
}

// profileSyncFolder syncs every changed profile in dir after one confirmation.
func (c client) profileSyncFolder(ctx context.Context, dir string, publish, yes, force, jsonOut bool, team string, in io.Reader, out io.Writer) error {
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
		printProfileFolderSyncPreview(out, dir, items)
	}
	if conflicts > 0 {
		if jsonOut {
			_ = encodeJSON(out, map[string]any{"profiles": items, "synced": 0})
		}
		return fmt.Errorf("%d profile%s changed on the Engine since your last sync: run `threadify profile pull <slug>` and merge, or pass --force", conflicts, plural(conflicts))
	}
	if pending == 0 {
		if jsonOut {
			return encodeJSON(out, map[string]any{"profiles": items, "synced": 0})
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
		fmt.Fprintf(out, "%s %d profile%s? [y/N]: ", verb, pending, plural(pending))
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
		if err := c.profileSync(ctx, item.File, publish, force, jsonOut, team, w); err != nil {
			failed++
			item.Error = err.Error()
			if !jsonOut {
				fmt.Fprintf(out, "%s: %v\n", item.Slug, err)
			}
			continue
		}
		synced++
		if jsonOut {
			item.Result = json.RawMessage(bytes.TrimSpace(buf.Bytes()))
		}
	}
	if jsonOut {
		if err := encodeJSON(out, map[string]any{"profiles": items, "synced": synced}); err != nil {
			return err
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d profile%s failed to sync", failed, pending, plural(pending))
	}
	return nil
}
