package deps

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bilt-dev/bilt-cli/internal/runner"
)

// InstallJS runs npm or yarn install in the project directory.
func InstallJS(ctx context.Context, r *runner.Runner, projectDir string, logFile *os.File) error {
	yarnLock := filepath.Join(projectDir, "yarn.lock")
	if _, err := os.Stat(yarnLock); err == nil {
		return r.RunWithLog(ctx, projectDir, logFile, "yarn", "install", "--frozen-lockfile")
	}

	packageLock := filepath.Join(projectDir, "package-lock.json")
	if _, err := os.Stat(packageLock); err == nil {
		return r.RunWithLog(ctx, projectDir, logFile, "npm", "ci")
	}

	return r.RunWithLog(ctx, projectDir, logFile, "npm", "install")
}

// IsExpoProject returns true if the project uses Expo (has app.json or app.config.ts/js).
func IsExpoProject(projectDir string) bool {
	for _, name := range []string{"app.json", "app.config.ts", "app.config.js"} {
		if _, err := os.Stat(filepath.Join(projectDir, name)); err == nil {
			return true
		}
	}
	return false
}

func NeedsExpoPrebuild(ctx context.Context, r *runner.Runner, projectDir string) (bool, error) {
	tracked, _, err := r.Run(ctx, projectDir, "git", "ls-files", "--", "ios")
	if err != nil {
		return false, fmt.Errorf("checking for a committed ios/ directory: %w", err)
	}
	return tracked == "", nil
}

// ExpoPrebuild runs `npx expo prebuild --platform ios` to generate the native ios/ directory.
func ExpoPrebuild(ctx context.Context, r *runner.Runner, projectDir string, logFile *os.File) error {
	return r.RunWithLog(
		ctx, projectDir, logFile, "npx", "expo", "prebuild", "--platform", "ios", "--clean", "--no-install",
	)
}

// InstallPods runs pod install in the ios/ directory.
func InstallPods(ctx context.Context, r *runner.Runner, projectDir string, logFile *os.File) error {
	iosDir := filepath.Join(projectDir, "ios")
	if _, err := os.Stat(iosDir); os.IsNotExist(err) {
		return fmt.Errorf("ios/ directory not found in project — run expo prebuild first")
	}
	err := r.RunWithLog(ctx, iosDir, logFile, "pod", "install")
	if err == nil {
		return nil
	}
	if !shouldRetryPodInstallWithRepoUpdate(logFile.Name()) {
		return err
	}

	_, _ = fmt.Fprintln(logFile, "\nRetrying pod install with --repo-update because CocoaPods specs appear to be stale.")
	return r.RunWithLog(ctx, iosDir, logFile, "pod", "install", "--repo-update")
}

func shouldRetryPodInstallWithRepoUpdate(logPath string) bool {
	content, err := os.ReadFile(logPath)
	if err != nil {
		return false
	}
	return logIndicatesStalePodSpecs(string(content))
}

// logIndicatesStalePodSpecs reports whether a pod install log shows the
// failure modes that a `--repo-update` retry can resolve.
func logIndicatesStalePodSpecs(log string) bool {
	lower := strings.ToLower(log)
	return strings.Contains(lower, "none of your spec sources contain a spec satisfying the dependency") ||
		strings.Contains(lower, "out-of-date source repos")
}
