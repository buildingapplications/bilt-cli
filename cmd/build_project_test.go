package cmd

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/bilt-dev/bilt-cli/internal/config"
	"github.com/bilt-dev/bilt-cli/internal/runner"
	"github.com/bilt-dev/bilt-cli/internal/xcode"
)

const fakeTool = `#!/bin/sh
tool=$(basename "$0")
echo "$tool $* | $EXPO_PUBLIC_A | $BILT_IOS_BUNDLE_ID" >> "$FAKE_CALLS"
case "$tool $*" in
  git*" clone "*)
    for dir; do :; done
    mkdir -p "$dir/.git" && echo '{}' > "$dir/app.json" ;;
  npx*) mkdir -p ios/App.xcworkspace ;;
  xcodebuild*-list) printf 'Schemes:\n    App\n' ;;
  xcodebuild*)
    while [ "$1" != -archivePath ]; do shift; done
    mkdir -p "$2/Products/Applications/App.app" ;;
  defaults*) echo "$FAKE_TEAMS" ;;
esac
`

func fakeMac(t *testing.T) (build func(bundleID string, teamIDs ...string) (calls []string, output string)) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	bin := t.TempDir()
	for _, tool := range []string{"git", "npm", "npx", "pod", "xcodebuild", "defaults", "xcrun"} {
		require.NoError(t, os.WriteFile(filepath.Join(bin, tool), []byte(fakeTool), 0755))
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("EXPO_PUBLIC_A", "from the shell")

	previousCfg, previousDevice, stdout := cfg, flagDevice, os.Stdout
	t.Cleanup(func() { cfg, flagDevice, os.Stdout = previousCfg, previousDevice, stdout })
	cfg = &config.Config{Projects: map[string]config.ProjectConfig{}}
	flagDevice = "PHONE"

	return func(bundleID string, teamIDs ...string) ([]string, string) {
		t.Helper()
		var teams strings.Builder
		for _, id := range teamIDs {
			fmt.Fprintf(&teams, "{\nteamID = %s;\nteamName = %s;\n}\n", id, id)
		}
		t.Setenv("FAKE_TEAMS", teams.String())
		callsPath := filepath.Join(t.TempDir(), "calls")
		t.Setenv("FAKE_CALLS", callsPath)
		out, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
		require.NoError(t, err)
		defer func() { _ = out.Close() }()
		os.Stdout = out

		token := &buildPayload{ProjectID: "p1", ProjectName: "App", BundleID: bundleID}
		require.NoError(t, buildProject(context.Background(), &runner.Runner{Logger: zap.NewNop()}, token, 10))

		calls, err := os.ReadFile(callsPath)
		require.NoError(t, err)
		output, err := os.ReadFile(out.Name())
		require.NoError(t, err)
		return strings.Split(strings.TrimSpace(string(calls)), "\n"), string(output)
	}
}

func callsOf(calls []string, prefix string) []string {
	var found []string
	for _, call := range calls {
		if strings.HasPrefix(call, prefix) {
			found = append(found, call)
		}
	}
	return found
}

func TestEveryBuildStepGetsTheAppsVariablesAndBundleID(t *testing.T) {
	serve(t, &fakeWebapp{status: http.StatusOK, body: `{"token":"jwt","variables":{"EXPO_PUBLIC_A":"from Bilt"}}`})
	build := fakeMac(t)

	calls, _ := build("me.owner.app", "TEAM1")

	assert.Equal(t,
		[]string{"npx expo prebuild --platform ios --clean --no-install | from Bilt | me.owner.app"},
		callsOf(calls, "npx"))
	for _, step := range []string{"npm", "pod", "xcodebuild archive"} {
		found := callsOf(calls, step)
		require.Len(t, found, 1, step)
		assert.True(t, strings.HasSuffix(found[0], " | from Bilt | me.owner.app"), found[0])
	}
}

func TestBuildShowsTheWebappsWarning(t *testing.T) {
	serve(t, &fakeWebapp{status: http.StatusOK, body: `{"token":"jwt","warning":"This build uses development's value."}`})

	_, output := fakeMac(t)("", "TEAM1")

	assert.Contains(t, output, "This build uses development's value.")
}

func TestBuildSignsWithTheOwnersTeamOnceTheBundleIDIsSet(t *testing.T) {
	serve(t, &fakeWebapp{status: http.StatusOK, body: `{"token":"jwt"}`})
	build := fakeMac(t)

	build("", "FREE")
	assert.Equal(t, "FREE", cfg.GetProject("p1").TeamID)
	calls, _ := build("me.owner.app", "PAID")

	assert.Contains(t, callsOf(calls, "xcodebuild archive")[0], "DEVELOPMENT_TEAM=PAID")
	saved := cfg.GetProject("p1")
	assert.Equal(t, "PAID", saved.TeamID)
	assert.Equal(t, "me.owner.app", saved.BundleID)
}

func TestSavedTeamIsReusedOnlyForTheSameBundleIDWhileXcodeHasIt(t *testing.T) {
	saved := config.ProjectConfig{TeamID: "PAID", BundleID: "me.owner.app"}
	teams := []xcode.XcodeTeam{{TeamID: "FREE"}, {TeamID: "PAID"}}

	assert.Equal(t, &teams[1], savedTeam(saved, "me.owner.app", teams))
	assert.Nil(t, savedTeam(saved, "me.owner.other", teams), "bundle ID changed")
	assert.Nil(t, savedTeam(saved, "me.owner.app", teams[:1]), "team left Xcode")
	assert.Nil(t, savedTeam(config.ProjectConfig{}, "", teams), "first build")
}
