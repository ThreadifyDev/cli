package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

const (
	defaultProfilesDir = "threadify/profiles"
	profileLockPath    = ".threadify/profiles.lock.json"
)

type profileLockEntry struct {
	Slug        string    `json:"slug"`
	File        string    `json:"file"`
	BaseVersion int       `json:"baseVersion"`
	ContentHash string    `json:"contentHash"`
	SyncedAt    time.Time `json:"syncedAt"`
}

type profileLockFile struct {
	Version  int                         `json:"version"`
	Profiles map[string]profileLockEntry `json:"profiles"`
}

func readProfileLock(path string) (profileLockFile, error) {
	lock := profileLockFile{Version: 1, Profiles: map[string]profileLockEntry{}}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return lock, nil
	}
	if err != nil {
		return lock, err
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return lock, err
	}
	if lock.Profiles == nil {
		lock.Profiles = map[string]profileLockEntry{}
	}
	return lock, nil
}

func writeProfileLock(path string, lock profileLockFile) error {
	if lock.Version == 0 {
		lock.Version = 1
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0644)
}
