// Package cache keeps each server's tool list on disk, so help and completion can
// answer without starting the server.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Format changes whenever Entry does; entries in another format are ignored.
const Format = 1

// maxIdle is how long an entry may go unread before it is deleted.
const maxIdle = 30 * 24 * time.Hour

// Entry is one server's tool list as of its last real call. Help and completion read it
// so they need no server; calls never trust it.
type Entry struct {
	Format   int                 `json:"format"`
	Mcpx     string              `json:"mcpx"`
	Fetched  time.Time           `json:"fetched"`
	Server   *mcp.Implementation `json:"server,omitempty"`
	Protocol string              `json:"protocolVersion,omitempty"`
	Tools    []*mcp.Tool         `json:"tools"`
}

func path(dir, key string) string {
	return filepath.Join(dir, key+".json")
}

// Read returns the entry for key, or nil when there is no usable one. A read marks the
// entry as used, which keeps it from being pruned.
func Read(dir, key string) *Entry {
	p := path(dir, key)
	data, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var e Entry
	if err := json.Unmarshal(data, &e); err != nil || e.Format != Format {
		return nil
	}
	now := time.Now()
	_ = os.Chtimes(p, now, now)
	return &e
}

// Write replaces the entry for key in one rename, so a concurrent reader sees the old
// entry or the new one, never part of one. It also deletes entries idle for too long.
func Write(dir, key string, e *Entry) error {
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
	if err := os.Rename(tmp.Name(), path(dir, key)); err != nil {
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
		stale := strings.HasSuffix(name, ".json") && now.Sub(info.ModTime()) > maxIdle
		orphan := strings.HasPrefix(name, ".tmp-") && now.Sub(info.ModTime()) > time.Hour
		if stale || orphan {
			os.Remove(filepath.Join(dir, name))
		}
	}
}

// Key names the entry for a server from the parts that identify it.
func Key(parts ...string) string {
	data, _ := json.Marshal(parts)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
