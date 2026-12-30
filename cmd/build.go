package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/bilt-dev/bilt-cli/internal/config"
	"github.com/bilt-dev/bilt-cli/internal/deps"
	"github.com/bilt-dev/bilt-cli/internal/device"
	gitpkg "github.com/bilt-dev/bilt-cli/internal/git"
	"github.com/bilt-dev/bilt-cli/internal/platform"
	"github.com/bilt-dev/bilt-cli/internal/prereq"
	"github.com/bilt-dev/bilt-cli/internal/runner"
	"github.com/bilt-dev/bilt-cli/internal/xcode"
	"github.com/bilt-dev/bilt-cli/pkg/ui"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"
)

var (
	flagDevice      string
	flagSkipInstall bool
)

var baseURL = "http://localhost:3000"

// SetBaseURL overrides the API base URL (called from main via ldflags).
func SetBaseURL(url string) {
	baseURL = strings.TrimRight(url, "/")
}

// buildPayload holds the build info fetched from the server.
type buildPayload struct {
	APIKey      string `json:"api_key"`
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	BundleID    string `json:"bundle_id"`
	Email       string `json:"email"`
}

var buildCmd = &cobra.Command{
	Use:   "build <code>",
	Short: "Build your app and install it on your iPhone",
	Long:  "Build your Bilt project as an iOS app and optionally install it on a connected device.\nGet a build code from https://bilt.me",
	Args:  cobra.ExactArgs(1),
	RunE:  runBuild,
}

func init() {
	buildCmd.Flags().StringVar(&flagDevice, "device", "", "Device UDID to install on")
	buildCmd.Flags().BoolVar(&flagSkipInstall, "skip-install", false, "Build only, don't install on device")
	rootCmd.AddCommand(buildCmd)
}

type serverError struct {
	status int
	reason string
}

func (e *serverError) Error() string {
	if e.reason == "" {
		return fmt.Sprintf("server error (HTTP %d)", e.status)
	}
	return fmt.Sprintf("server error (HTTP %d): %s", e.status, e.reason)
}

func callServer(req *http.Request, out any) error {
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("connecting to server: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var refusal struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &refusal)
		return &serverError{status: resp.StatusCode, reason: refusal.Error}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("parsing response: %w", err)
	}
	return nil
}

// exchangeCode fetches the build payload from the server using a short build code.
func exchangeCode(code string) (*buildPayload, error) {
	req, err := http.NewRequest(http.MethodGet, baseURL+"/api/cli/auth/exchange?code="+code, nil)
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("X-Bilt-CLI-Version", rootCmd.Version)

	var p buildPayload
	if err := callServer(req, &p); err != nil {
		var refused *serverError
		if errors.As(err, &refused) && refused.status == http.StatusNotFound {
			return nil, fmt.Errorf("build code expired or invalid")
		}
		return nil, err
	}
	if p.ProjectID == "" || p.APIKey == "" {
		return nil, fmt.Errorf("server returned incomplete build info")
	}

	return &p, nil
}

type gitSource struct {
	Token     string            `json:"token"`
	Remote    string            `json:"git_remote"`
	Variables map[string]string `json:"variables"`
	Warning   string            `json:"warning"`
}

func appEnv(variables map[string]string, bundleID string) []string {
	var env []string
	for name, value := range variables {
		env = append(env, name+"="+value)
	}
	if bundleID != "" {
		env = append(env, "BILT_IOS_BUNDLE_ID="+bundleID)
	}
	return env
}

func fetchGitToken(ctx context.Context, apiKey string) (*gitSource, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/cli/git-token", nil)
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	var source gitSource
	if err := callServer(req, &source); err != nil {
		return nil, err
	}
	return &source, nil
}

func runBuild(cmd *cobra.Command, args []string) error {
	if !platform.IsMacOS() {
		fmt.Println(ui.FormatError("macOS required",
			"bilt build requires macOS with Xcode installed"))
		return fmt.Errorf("bilt build requires macOS with Xcode installed")
	}

	// Exchange the short code for build info
	fmt.Println()
	fmt.Printf("  %s Fetching build info...\n", ui.Arrow)
	payload, err := exchangeCode(args[0])
	var refused *serverError
	if errors.As(err, &refused) && refused.status == http.StatusUpgradeRequired {
		fmt.Println(ui.FormatError("Update bilt", refused.reason))
		return err
	}
	if err != nil {
		fmt.Println(ui.FormatError("Invalid build code", err.Error()))
		return fmt.Errorf("invalid build code: %w", err)
	}

	if payload.Email != "" {
		fmt.Printf("  %s Building as %s\n", ui.CheckMark, ui.Bold.Render(payload.Email))
	}

	return runLocalBuild(cmd, payload)
}

func runLocalBuild(cmd *cobra.Command, token *buildPayload) error {
	ctx := cmd.Context()
	totalSteps := 8
	if !flagSkipInstall {
		totalSteps += 2
	}

	fmt.Println()

	// ── Step 1: Project info ───────────────────────────────────────────
	printStep(1, totalSteps, fmt.Sprintf("Project: %s", ui.Highlight.Render(token.ProjectName)), "done")
	fmt.Println()

	// ── Step 2: Prerequisites ───────────────────────────────────────────
	printStep(2, totalSteps, "Checking prerequisites", "active")
	results := prereq.CheckAll(ctx, run)

	var criticalFailures []prereq.CheckResult
	for _, r := range results {
		if r.Critical && !r.OK {
			criticalFailures = append(criticalFailures, r)
		}
	}

	if len(criticalFailures) > 0 {
		hasFailure := false
		for _, r := range criticalFailures {
			if r.FixFunc != nil {
				_, fixErr := withSpinner(fmt.Sprintf("Installing %s...", r.Name), func() (string, error) {
					return "", r.FixFunc(ctx, run)
				})
				if fixErr != nil {
					fmt.Printf("      %s %s: %s\n", ui.CrossMark, r.Name, fixErr)
					if r.FixHint != "" {
						fmt.Println(ui.Hint(r.FixHint))
					}
					hasFailure = true
				} else {
					fmt.Printf("      %s %s installed\n", ui.CheckMark, r.Name)
				}
			} else {
				fmt.Printf("      %s %s\n", ui.CrossMark, r.Detail)
				if r.FixHint != "" {
					fmt.Println(ui.Hint(r.FixHint))
				}
				hasFailure = true
			}
		}
		if hasFailure {
			printStep(2, totalSteps, "Prerequisites check failed", "fail")
			return fmt.Errorf("missing prerequisites — fix the issues above and try again")
		}
	}

	printStep(2, totalSteps, "All prerequisites met", "done")
	fmt.Println()

	return buildProject(ctx, run, token, totalSteps)
}

func buildProject(ctx context.Context, run *runner.Runner, token *buildPayload, totalSteps int) error {
	buildDir := filepath.Join(config.BiltDir(), "builds", token.ProjectID)
	logDir := filepath.Join(config.BiltDir(), "logs")
	_ = os.MkdirAll(buildDir, 0755)
	_ = os.MkdirAll(logDir, 0755)

	// ── Step 3: Clone / update ──────────────────────────────────────────
	printStep(3, totalSteps, "Fetching project source", "active")
	var source *gitSource
	projectDir, err := withSpinner("Cloning repository...", func() (string, error) {
		var err error
		if source, err = fetchGitToken(ctx, token.APIKey); err != nil {
			return "", err
		}
		return gitpkg.CloneOrUpdate(ctx, run, token.ProjectID, source.Remote, source.Token)
	})
	if err != nil {
		printStep(3, totalSteps, "Clone failed", "fail")
		return err
	}
	printStep(3, totalSteps, "Source ready", "done")
	if source.Warning != "" {
		fmt.Printf("  %s %s\n", ui.WarnMark, source.Warning)
	}
	fmt.Println()
	run = run.WithEnv(appEnv(source.Variables, token.BundleID))

	// Detect if this is an Expo project that needs prebuild
	needsPrebuild, err := deps.NeedsExpoPrebuild(ctx, run, projectDir)
	if err != nil {
		return err
	}
	if needsPrebuild {
		totalSteps++
	}

	// Create build log file
	timestamp := time.Now().Format("20060102-150405")
	logPath := filepath.Join(logDir, fmt.Sprintf("build-%s-%s.log", token.ProjectID, timestamp))
	logFile, err := os.Create(logPath)
	if err != nil {
		return fmt.Errorf("creating log file: %w", err)
	}
	defer func() { _ = logFile.Close() }()

	step := 4

	// ── Step 4: Install JS dependencies ─────────────────────────────────
	printStep(step, totalSteps, "Installing dependencies", "active")
	_, err = withSpinner("Installing JS dependencies...", func() (string, error) {
		return "", deps.InstallJS(ctx, run, projectDir, logFile)
	})
	if err != nil {
		printStep(step, totalSteps, "Dependency install failed", "fail")
		return buildError("npm/yarn install failed", logPath, err)
	}
	printStep(step, totalSteps, "Dependencies installed", "done")
	fmt.Println()
	step++

	// ── Step 5 (Expo only): Generate native project ─────────────────────
	if needsPrebuild {
		printStep(step, totalSteps, "Generating iOS project", "active")
		_, err = withSpinner("Running expo prebuild...", func() (string, error) {
			return "", deps.ExpoPrebuild(ctx, run, projectDir, logFile)
		})
		if err != nil {
			printStep(step, totalSteps, "Expo prebuild failed", "fail")
			return buildError("expo prebuild failed", logPath, err)
		}
		printStep(step, totalSteps, "iOS project generated", "done")
		fmt.Println()
		step++
	}

	// ── Step N: Install CocoaPods ───────────────────────────────────────
	printStep(step, totalSteps, "Installing CocoaPods", "active")
	_, err = withSpinner("Running pod install...", func() (string, error) {
		return "", deps.InstallPods(ctx, run, projectDir, logFile)
	})
	if err != nil {
		printStep(step, totalSteps, "Pod install failed", "fail")
		return buildError("pod install failed", logPath, err)
	}
	printStep(step, totalSteps, "CocoaPods installed", "done")
	fmt.Println()
	step++

	// ── Step N+1: Detect workspace + scheme ─────────────────────────────
	printStep(step, totalSteps, "Detecting workspace", "active")
	workspace, err := xcode.FindWorkspace(projectDir)
	if err != nil {
		printStep(step, totalSteps, "Workspace detection failed", "fail")
		return fmt.Errorf("finding workspace: %w", err)
	}

	schemes, err := xcode.ListSchemes(ctx, run, projectDir, workspace)
	if err != nil {
		return fmt.Errorf("listing schemes: %w", err)
	}
	if len(schemes) == 0 {
		return fmt.Errorf("no schemes found in workspace")
	}

	scheme := cfg.GetProject(token.ProjectID).Scheme
	if scheme == "" || !containsString(schemes, scheme) {
		scheme = xcode.PickAppScheme(schemes, workspace)
	}
	if scheme == "" {
		return fmt.Errorf("could not determine app scheme from workspace")
	}

	printStep(step, totalSteps,
		fmt.Sprintf("Workspace: %s, Scheme: %s",
			ui.Highlight.Render(workspace), ui.Highlight.Render(scheme)),
		"done")
	fmt.Println()
	step++

	// ── Detect signing team ──────────────────────────────────────────────
	printStep(step, totalSteps, "Detecting signing team", "active")
	xcodeTeams, teamErr := xcode.FindXcodeTeams()
	if teamErr != nil || len(xcodeTeams) == 0 {
		printStep(step, totalSteps, "No signing team found", "fail")
		fmt.Println(ui.Hint("Open Xcode → Settings → Accounts → Add your Apple ID"))
		return fmt.Errorf("no signing team configured in Xcode")
	}
	team := savedTeam(cfg.GetProject(token.ProjectID), token.BundleID, xcodeTeams)
	if team == nil {
		if team, err = pickTeam(xcodeTeams); err != nil {
			return err
		}
	}
	printStep(step, totalSteps,
		fmt.Sprintf("Team: %s %s", team.TeamName, ui.Muted.Render("("+team.TeamID+")")),
		"done")
	fmt.Println()
	step++

	// ── Detect target device before archive ─────────────────────────────
	targetUDID := flagDevice
	if !flagSkipInstall {
		printStep(step, totalSteps, "Detecting device", "active")
		deviceUDID, deviceLabel, deviceErr := selectTargetDevice(ctx, targetUDID)
		if deviceErr != nil {
			printStep(step, totalSteps, "No device available", "fail")
			fmt.Println(ui.Hint("Connect and unlock your iPhone, trust this Mac, and enable Developer Mode."))
			return deviceErr
		}
		targetUDID = deviceUDID
		printStep(step, totalSteps, fmt.Sprintf("Device: %s", deviceLabel), "done")
		fmt.Println()
		step++
	}

	// ── Build (archive) ─────────────────────────────────────────────────
	if err := xcode.PatchTeamID(projectDir, team.TeamID); err != nil {
		logger.Warn("failed to patch team ID in pbxproj", zap.Error(err))
	}

	printStep(step, totalSteps, "Building iOS app", "active")
	archivePath := filepath.Join(buildDir, "App.xcarchive")
	derivedDataPath := filepath.Join(config.BiltDir(), "derived-data", token.ProjectID)

	buildStart := time.Now()
	_, err = withSpinner("Compiling — this may take a few minutes...", func() (string, error) {
		return "", xcode.Archive(ctx, run, xcode.ArchiveOptions{
			ProjectDir:      projectDir,
			Workspace:       workspace,
			Scheme:          scheme,
			TeamID:          team.TeamID,
			DeviceUDID:      targetUDID,
			ArchivePath:     archivePath,
			DerivedDataPath: derivedDataPath,
			LogFile:         logFile,
		})
	})
	buildDuration := time.Since(buildStart)
	if err != nil {
		printStep(step, totalSteps, "Build failed", "fail")
		return xcodeBuildError(logPath, err)
	}
	printStep(step, totalSteps, fmt.Sprintf("Built in %s", formatDuration(buildDuration)), "done")

	appPath, err := xcode.FindAppInArchive(archivePath)
	if err != nil {
		return fmt.Errorf("finding app in archive: %w", err)
	}
	fmt.Println()
	step++

	// ── Install on device ───────────────────────────────────────────────
	if flagSkipInstall {
		printSummary(token.ProjectName, token.BundleID, appPath, buildDuration)
		return nil
	}

	printStep(step, totalSteps, "Installing on device", "active")

	_, err = withSpinner("Installing on device...", func() (string, error) {
		return "", device.Install(ctx, run, targetUDID, appPath)
	})
	if err != nil {
		printStep(step, totalSteps, "Install failed", "fail")
		fmt.Println(ui.Hint("The app was built successfully — you can install it manually."))
		fmt.Println(ui.Hint(appPath))
	} else {
		printStep(step, totalSteps, "Installed! Open the app on your device", "done")
	}
	fmt.Println()

	printSummary(token.ProjectName, token.BundleID, appPath, buildDuration)

	// Cache project config
	_ = cfg.SetProject(token.ProjectID, config.ProjectConfig{
		LastBuild: time.Now(),
		TeamID:    team.TeamID,
		BundleID:  token.BundleID,
		Scheme:    scheme,
		Workspace: workspace,
	})

	pruneOldLogs(20)

	return nil
}

func savedTeam(saved config.ProjectConfig, bundleID string, teams []xcode.XcodeTeam) *xcode.XcodeTeam {
	if saved.BundleID != bundleID {
		return nil
	}
	for i := range teams {
		if teams[i].TeamID == saved.TeamID {
			return &teams[i]
		}
	}
	return nil
}

func pickTeam(teams []xcode.XcodeTeam) (*xcode.XcodeTeam, error) {
	if len(teams) == 1 {
		return &teams[0], nil
	}
	items := make([]ui.SelectItem, len(teams))
	for i, t := range teams {
		items[i] = ui.SelectItem{Label: t.TeamName, Desc: t.TeamID}
	}
	choice, err := ui.Select("Select a signing team:", items)
	if err != nil {
		return nil, fmt.Errorf("selection failed: %w", err)
	}
	if choice < 0 {
		return nil, fmt.Errorf("cancelled")
	}
	return &teams[choice], nil
}

func selectTargetDevice(ctx context.Context, requestedUDID string) (string, string, error) {
	if requestedUDID != "" {
		return requestedUDID, requestedUDID, nil
	}

	devices, err := device.Detect(ctx, run)
	if err != nil {
		return "", "", fmt.Errorf("detecting iPhone: %w", err)
	}
	if len(devices) == 0 {
		return "", "", fmt.Errorf("no iPhone connected")
	}
	if len(devices) == 1 {
		d := devices[0]
		return d.UDID, formatDeviceLabel(d), nil
	}

	items := make([]ui.SelectItem, len(devices))
	for i, d := range devices {
		items[i] = ui.SelectItem{
			Label: d.Name,
			Desc:  fmt.Sprintf("%s · %s", d.Model, d.Connection),
		}
	}
	choice, err := ui.Select("Select a device:", items)
	if err != nil {
		return "", "", fmt.Errorf("selection failed: %w", err)
	}
	if choice < 0 {
		return "", "", fmt.Errorf("cancelled")
	}

	d := devices[choice]
	return d.UDID, formatDeviceLabel(d), nil
}

func formatDeviceLabel(d device.Device) string {
	details := []string{}
	if d.Model != "" {
		details = append(details, d.Model)
	}
	if d.Connection != "" {
		details = append(details, d.Connection)
	}
	if len(details) == 0 {
		return d.Name
	}
	return fmt.Sprintf("%s %s", d.Name, ui.Muted.Render("("+strings.Join(details, " · ")+")"))
}

func printStep(current, total int, label, status string) {
	fmt.Println(ui.StepLine(current, total, label, status))
}

func printSummary(appName, bundleID, appPath string, buildDuration time.Duration) {
	var lines []string
	lines = append(lines, fmt.Sprintf("  %s  Build Complete", ui.Bold.Render("")))
	lines = append(lines, "")
	lines = append(lines, ui.FormatKeyValue("App", appName, 10))
	if bundleID != "" {
		lines = append(lines, ui.FormatKeyValue("Bundle", bundleID, 10))
	}
	lines = append(lines, ui.FormatKeyValue("Duration", formatDuration(buildDuration), 10))
	lines = append(lines, ui.FormatKeyValue("Output", ui.Muted.Render(appPath), 10))

	fmt.Println(ui.SuccessBox.Render(strings.Join(lines, "\n")))
	fmt.Println()
	fmt.Printf("  %s Free provisioning apps expire in 7 days. To renew, open %s in Bilt for a new command.\n",
		ui.WarnMark, ui.Bold.Render("Build on iPhone"))
}

func buildError(what, logPath string, err error) error {
	fmt.Print(ui.FormatError(what,
		fmt.Sprintf("Full log: %s", logPath)))
	return fmt.Errorf("%s: %w", what, err)
}

func xcodeBuildError(logPath string, err error) error {
	hints := []string{}

	data, readErr := os.ReadFile(logPath)
	if readErr == nil {
		logContent := strings.ToLower(string(data))

		switch {
		case strings.Contains(logContent, "no account for team"):
			hints = append(hints,
				"The selected team ID isn't signed into Xcode.",
				"Open Xcode → Settings → Accounts and sign in with the matching Apple ID.")
		case strings.Contains(logContent, "no signing certificate"):
			hints = append(hints,
				"Sign into your Apple ID in Xcode: Settings → Accounts")
		case strings.Contains(logContent, "your team has no devices from which to generate a provisioning profile"):
			hints = append(hints,
				"Xcode couldn't create a provisioning profile because this team has no registered devices.",
				"Connect your iPhone, unlock it, trust this Mac, and try again.")
		case strings.Contains(logContent, "no profiles for"):
			hints = append(hints,
				"Xcode couldn't provision the app.",
				"Connect your iPhone and try again so Xcode can register it for this team.")
		case strings.Contains(logContent, "provisioning profile"):
			hints = append(hints,
				"Make sure Developer Mode is enabled on your device.")
		case strings.Contains(logContent, "unable to find a destination matching the provided destination specifier") &&
			strings.Contains(logContent, "is not installed. please download and install the platform"):
			hints = append(hints,
				"Xcode is missing device support for your iPhone's iOS version.",
				"Open Xcode → Settings → Components and install the matching iOS platform.")
		case strings.Contains(logContent, "no space left on device"):
			hints = append(hints,
				"Your Mac ran out of disk space while Xcode was archiving the app.",
				"Free more space, then retry with a fresh build code.")
		}
	}

	hints = append(hints, fmt.Sprintf("Full log: %s", logPath))
	fmt.Print(ui.FormatError("xcodebuild failed", hints...))
	return fmt.Errorf("build failed: %w", err)
}

func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%.0fs", d.Seconds())
	}
	m := int(d.Minutes())
	s := int(d.Seconds()) % 60
	return fmt.Sprintf("%dm %ds", m, s)
}

func containsString(ss []string, s string) bool {
	for _, v := range ss {
		if v == s {
			return true
		}
	}
	return false
}

type spinnerModel struct {
	spinner spinner.Model
	message string
	done    bool
}

type spinnerDoneMsg struct{}

func newSpinnerModel(msg string) spinnerModel {
	s := spinner.New()
	s.Spinner = spinner.Dot
	s.Style = lipgloss.NewStyle().Foreground(ui.ColorPrimary)
	return spinnerModel{spinner: s, message: msg}
}

func (m spinnerModel) Init() tea.Cmd {
	return m.spinner.Tick
}

func (m spinnerModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if _, ok := msg.(spinnerDoneMsg); ok {
		m.done = true
		return m, tea.Quit
	}
	var cmd tea.Cmd
	m.spinner, cmd = m.spinner.Update(msg)
	return m, cmd
}

func (m spinnerModel) View() string {
	if m.done {
		return ""
	}
	return fmt.Sprintf("      %s %s", m.spinner.View(), ui.Muted.Render(m.message))
}

func withSpinner[T any](message string, fn func() (T, error)) (T, error) {
	var result T
	var fnErr error
	done := make(chan struct{})

	go func() {
		result, fnErr = fn()
		close(done)
	}()

	m := newSpinnerModel(message)
	p := tea.NewProgram(m, tea.WithOutput(os.Stderr))

	go func() {
		<-done
		p.Send(spinnerDoneMsg{})
	}()

	if _, err := p.Run(); err != nil {
		<-done
	}

	return result, fnErr
}
