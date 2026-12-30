package cmd

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/bilt-dev/bilt-cli/internal/config"
)

func TestPruneOldLogsGoesByAgeAcrossProjects(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	logDir := filepath.Join(config.BiltDir(), "logs")
	require.NoError(t, os.MkdirAll(logDir, 0755))
	for age, name := range []string{"build-a-3.log", "build-c-2.log", "build-b-1.log", "bilt.log"} {
		path := filepath.Join(logDir, name)
		require.NoError(t, os.WriteFile(path, nil, 0644))
		written := time.Now().Add(-time.Duration(age) * time.Hour)
		require.NoError(t, os.Chtimes(path, written, written))
	}

	pruneOldLogs(2)

	entries, err := os.ReadDir(logDir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.Equal(t, []string{"bilt.log", "build-a-3.log", "build-c-2.log"}, names)
}
