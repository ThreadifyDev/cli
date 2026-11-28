package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

const (
	defaultRulebooksDir = "threadify/rulebooks"
	rulebookLockPath    = ".threadify/rulebooks.lock.json"
)

type rulebookLockEntry struct {
	Name        string    `json:"name"`
	File        string    `json:"file"`
	BaseVersion int       `json:"baseVersion"`
	ContentHash string    `json:"contentHash"`
	SyncedAt    time.Time `json:"syncedAt"`
}

type rulebookLockFile struct {
	Version   int                          `json:"version"`
	Rulebooks map[string]rulebookLockEntry `json:"rulebooks"`
}

func readRulebookLock(path string) (rulebookLockFile, error) {
	lock := rulebookLockFile{Version: 1, Rulebooks: map[string]rulebookLockEntry{}}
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
	if lock.Rulebooks == nil {
		lock.Rulebooks = map[string]rulebookLockEntry{}
	}
	return lock, nil
}

func writeRulebookLock(path string, lock rulebookLockFile) error {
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

func hashText(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
