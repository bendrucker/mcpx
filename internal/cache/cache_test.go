package cache

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteRead(t *testing.T) {
	dir := t.TempDir()
	assert.Nil(t, Read(dir, "k"))

	e := &Entry{Format: Format, Mcpx: "dev", Server: &mcp.Implementation{Name: "Example", Version: "1.0"}, Tools: []*mcp.Tool{{Name: "SearchItems"}}}
	require.NoError(t, Write(dir, "k", e))

	got := Read(dir, "k")
	require.NotNil(t, got)
	assert.Equal(t, "Example", got.Server.Name)
	assert.Equal(t, "SearchItems", got.Tools[0].Name)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary files are left behind")
}

func TestRead_otherFormat(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, Write(dir, "k", &Entry{Format: Format + 1}))
	assert.Nil(t, Read(dir, "k"))
}

func TestWrite_prunesIdleEntries(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, Write(dir, "old", &Entry{Format: Format}))
	idle := time.Now().Add(-maxIdle - time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "old.json"), idle, idle))

	require.NoError(t, Write(dir, "new", &Entry{Format: Format}))
	assert.Nil(t, Read(dir, "old"))
	assert.NotNil(t, Read(dir, "new"))
}

func TestKey(t *testing.T) {
	assert.Equal(t, Key("stdio", "/bin/a"), Key("stdio", "/bin/a"))
	assert.NotEqual(t, Key("stdio", "/bin/a", "b"), Key("stdio", "/bin/a b"))
}
