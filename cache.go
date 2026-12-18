package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// cacheFormat changes whenever cacheEntry does; entries in another format are ignored.
const cacheFormat = 1

// cacheMaxIdle is how long an entry may go unread before it is deleted.
const cacheMaxIdle = 30 * 24 * time.Hour

// cacheEntry is one server's tool list as of its last real call. Help and completion read
// it so they need no server; calls never trust it.
type cacheEntry struct {
	Format   int                 `json:"format"`
	Mcpx     string              `json:"mcpx"`
	Fetched  time.Time           `json:"fetched"`
	Server   *mcp.Implementation `json:"server,omitempty"`
	Protocol string              `json:"protocolVersion,omitempty"`
	Tools    []*mcp.Tool         `json:"tools"`
}

// resolve returns the original name of the tool a command line names, by command or
// original name, and whether any tool matched.
func (e *cacheEntry) resolve(name string) (string, bool) {
	names := make([]string, len(e.Tools))
	for i, t := range e.Tools {
		names[i] = t.Name
	}
	for original, command := range aliases(names, reserved) {
		if command == name || original == name {
			return original, true
		}
	}
	return name, false
}

func cachePath(dir, key string) string {
	return filepath.Join(dir, key+".json")
}

// readCache returns the entry for key, or nil when there is no usable one. A read marks the
// entry as used, which keeps it from being pruned.
func readCache(dir, key string) *cacheEntry {
	path := cachePath(dir, key)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var e cacheEntry
	if err := json.Unmarshal(data, &e); err != nil || e.Format != cacheFormat {
		return nil
	}
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	return &e
}

// writeCache replaces the entry for key in one rename, so a concurrent reader sees the old
// entry or the new one, never part of one. It also deletes entries idle for too long.
func writeCache(dir, key string, e *cacheEntry) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), cachePath(dir, key)); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	prune(dir, time.Now())
	return nil
}

func prune(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, d := range entries {
		info, err := d.Info()
		if err != nil {
			continue
		}
		name := d.Name()
		stale := strings.HasSuffix(name, ".json") && now.Sub(info.ModTime()) > cacheMaxIdle
		orphan := strings.HasPrefix(name, ".tmp-") && now.Sub(info.ModTime()) > time.Hour
		if stale || orphan {
			os.Remove(filepath.Join(dir, name))
		}
	}
}
