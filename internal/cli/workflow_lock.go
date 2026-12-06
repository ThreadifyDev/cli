package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

const (
	defaultWorkflowsDir = "threadify/workflows"
	workflowLockPath    = ".threadify/workflows.lock.json"
)

type workflowLockEntry struct {
	Name        string    `json:"name"`
	File        string    `json:"file"`
	BaseVersion int       `json:"baseVersion"`
	ContentHash string    `json:"contentHash"`
	SyncedAt    time.Time `json:"syncedAt"`
}

type workflowLockFile struct {
	Version   int                          `json:"version"`
	Workflows map[string]workflowLockEntry `json:"workflows"`
}

func readWorkflowLock(path string) (workflowLockFile, error) {
	lock := workflowLockFile{Version: 1, Workflows: map[string]workflowLockEntry{}}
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
	if lock.Workflows == nil {
		lock.Workflows = map[string]workflowLockEntry{}
	}
	return lock, nil
}

func writeWorkflowLock(path string, lock workflowLockFile) error {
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
