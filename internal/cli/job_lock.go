package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

const (
	defaultJobsDir = "threadify/jobs"
	jobLockPath    = ".threadify/jobs.lock.json"
)

type jobLockEntry struct {
	Name        string    `json:"name"`
	File        string    `json:"file"`
	BaseVersion int       `json:"baseVersion"`
	ContentHash string    `json:"contentHash"`
	SyncedAt    time.Time `json:"syncedAt"`
}

type jobLockFile struct {
	Version int                     `json:"version"`
	Jobs    map[string]jobLockEntry `json:"jobs"`
}

func readJobLock(path string) (jobLockFile, error) {
	lock := jobLockFile{Version: 1, Jobs: map[string]jobLockEntry{}}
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
	if lock.Jobs == nil {
		lock.Jobs = map[string]jobLockEntry{}
	}
	return lock, nil
}

func writeJobLock(path string, lock jobLockFile) error {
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
