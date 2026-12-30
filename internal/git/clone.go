package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/bilt-dev/bilt-cli/internal/config"
	"github.com/bilt-dev/bilt-cli/internal/runner"
)

const authHeaderEnv = "BILT_GIT_AUTH_HEADER"

func projectDir(projectID string) string {
	return filepath.Join(config.BiltDir(), "projects", projectID)
}

// authenticated runs git with the token as a header scoped to this command and repository.
func authenticated(
	ctx context.Context, r *runner.Runner, dir, remote, token string, args ...string,
) error {
	prefix := []string{
		"-c", "credential.helper=",
		"--config-env=http." + remote + ".extraHeader=" + authHeaderEnv,
	}
	env := []string{authHeaderEnv + "=Authorization: Bearer " + token, "GIT_TERMINAL_PROMPT=0"}
	_, _, err := r.WithEnv(env).Run(ctx, dir, "git", append(prefix, args...)...)
	return err
}

// CloneOrUpdate clones the repo if it doesn't exist, or pulls latest changes.
// Returns the project directory path.
func CloneOrUpdate(ctx context.Context, r *runner.Runner, projectID, remote, token string) (string, error) {
	dir := projectDir(projectID)

	gitDir := filepath.Join(dir, ".git")
	if info, err := os.Stat(gitDir); err == nil && info.IsDir() {
		if _, _, err := r.Run(ctx, dir, "git", "remote", "set-url", "origin", remote); err != nil {
			return dir, fmt.Errorf("updating project remote: %w", err)
		}
		if err := authenticated(ctx, r, dir, remote, token, "pull", "--ff-only"); err != nil {
			return dir, fmt.Errorf("updating project: %w", err)
		}
		return dir, nil
	}

	// Clone fresh
	if err := os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
		return "", fmt.Errorf("creating projects directory: %w", err)
	}

	if err := authenticated(ctx, r, "", remote, token, "clone", remote, dir); err != nil {
		return "", fmt.Errorf("cloning project: %w", err)
	}
	return dir, nil
}
