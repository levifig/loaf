package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// claudeCodeInstallTarget is the install target that gives Claude Code the
// Loaf plugin. Loaf copies the plugin that ships with the running loaf into one
// fixed folder (see install_claude_code_folder.go) and asks the `claude` CLI to
// add that folder as a marketplace and install the plugin from it. Plugin hooks
// resolve the user-managed loaf on PATH.
const claudeCodeInstallTarget = "claude-code"

// claudePluginCLI is the seam to `claude plugin ...`. Production execs the
// binary on PATH; tests substitute a recorder.
type claudePluginCLI interface {
	run(args ...string) (string, error)
}

type execClaudePluginCLI struct{}

func (execClaudePluginCLI) run(args ...string) (string, error) {
	cmd := exec.Command("claude", append([]string{"plugin"}, args...)...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail != "" {
			return "", fmt.Errorf("claude plugin %s: %w: %s", strings.Join(args, " "), err, detail)
		}
		return "", fmt.Errorf("claude plugin %s: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

func (r Runner) claudePluginCLI() claudePluginCLI {
	if r.ClaudePluginCLI != nil {
		return r.ClaudePluginCLI
	}
	return execClaudePluginCLI{}
}

// claudeMarketplaceIdentity is what the distribution declares about itself in
// .claude-plugin/marketplace.json: the marketplace name Claude Code will know
// it by and the plugin it offers.
type claudeMarketplaceIdentity struct {
	Name       string
	Path       string
	PluginName string
	PluginID   string
}

func readClaudeMarketplaceIdentity(loafRoot string) (claudeMarketplaceIdentity, error) {
	manifestPath := filepath.Join(loafRoot, ".claude-plugin", "marketplace.json")
	body, err := os.ReadFile(manifestPath)
	if err != nil {
		return claudeMarketplaceIdentity{}, fmt.Errorf("this Loaf distribution has no Claude Code marketplace manifest at %s", manifestPath)
	}
	var manifest struct {
		Name    string `json:"name"`
		Plugins []struct {
			Name string `json:"name"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		return claudeMarketplaceIdentity{}, fmt.Errorf("parse %s: %w", manifestPath, err)
	}
	if strings.TrimSpace(manifest.Name) == "" || len(manifest.Plugins) == 0 || strings.TrimSpace(manifest.Plugins[0].Name) == "" {
		return claudeMarketplaceIdentity{}, fmt.Errorf("%s must declare a marketplace name and at least one plugin", manifestPath)
	}
	return claudeMarketplaceIdentity{
		Name:       manifest.Name,
		Path:       loafRoot,
		PluginName: manifest.Plugins[0].Name,
		PluginID:   manifest.Plugins[0].Name + "@" + manifest.Name,
	}, nil
}

type claudeMarketplaceEntry struct {
	Name            string `json:"name"`
	Source          string `json:"source"`
	Path            string `json:"path"`
	InstallLocation string `json:"installLocation"`
}

type claudeInstalledPlugin struct {
	ID          string `json:"id"`
	Version     string `json:"version"`
	Scope       string `json:"scope"`
	Enabled     bool   `json:"enabled"`
	InstallPath string `json:"installPath"`
}

func readClaudeMarketplaces(cli claudePluginCLI) ([]claudeMarketplaceEntry, error) {
	out, err := cli.run("marketplace", "list", "--json")
	if err != nil {
		return nil, err
	}
	var entries []claudeMarketplaceEntry
	if err := json.Unmarshal([]byte(out), &entries); err != nil {
		return nil, fmt.Errorf("parse claude plugin marketplace list --json: %w", err)
	}
	return entries, nil
}

func readClaudeInstalledPlugins(cli claudePluginCLI) ([]claudeInstalledPlugin, error) {
	out, err := cli.run("list", "--json")
	if err != nil {
		return nil, err
	}
	var plugins []claudeInstalledPlugin
	if err := json.Unmarshal([]byte(out), &plugins); err != nil {
		return nil, fmt.Errorf("parse claude plugin list --json: %w", err)
	}
	return plugins, nil
}

// claudeCodePluginPlan is the read-only decision for the Claude Code target:
// what the folder, marketplace and plugin actions will be, in the same
// vocabulary the dry-run plan uses for every other target.
type claudeCodePluginPlan struct {
	// Identity.Path is the fixed folder, not the distribution.
	Identity    claudeMarketplaceIdentity
	Folder      artifactPlanDecision
	Marketplace artifactPlanDecision
	Plugin      artifactPlanDecision
	// Registered reports a marketplace of Loaf's name in any form.
	Registered bool
	// MoveFrom is the earlier location Loaf registered the marketplace at. A
	// non-empty value makes the marketplace action a move, which needs consent.
	MoveFrom  string
	Installed bool
	// Disabled reports a plugin that is installed and enabled in no scope.
	Disabled bool
	Blocked  bool

	source  string
	desired string
}

// planClaudeCodePlugin reads Claude Code's marketplace and plugin state and
// decides. home is the fixed folder Claude Code should read the plugin from.
// A marketplace of Loaf's name that Loaf did not register is a conflict, never
// something to replace.
func planClaudeCodePlugin(cli claudePluginCLI, loafRoot, home string, upgrade bool) (claudeCodePluginPlan, error) {
	identity, err := readClaudeMarketplaceIdentity(loafRoot)
	if err != nil {
		return claudeCodePluginPlan{}, err
	}
	identity.Path = home
	marketplaces, err := readClaudeMarketplaces(cli)
	if err != nil {
		return claudeCodePluginPlan{}, err
	}
	plugins, err := readClaudeInstalledPlugins(cli)
	if err != nil {
		return claudeCodePluginPlan{}, err
	}

	plan := claudeCodePluginPlan{Identity: identity, source: loafRoot}
	plan.Folder, plan.desired, err = planClaudePluginFolder(loafRoot, home)
	if err != nil {
		return claudeCodePluginPlan{}, err
	}
	blockedBy := ""
	if plan.Folder.Action == planActionConflict {
		plan.Blocked = true
		blockedBy = "the plugin folder conflict"
	}

	plan.Marketplace = artifactPlanDecision{
		ID:          "marketplace",
		Kind:        "claude-marketplace",
		Destination: identity.Name,
		Action:      planActionCreate,
		Detail:      "claude plugin marketplace add " + home,
	}
	for _, entry := range marketplaces {
		if entry.Name != identity.Name {
			continue
		}
		plan.Registered = true
		registered := entry.Path
		if registered == "" {
			registered = entry.InstallLocation
		}
		switch {
		case entry.Source == "directory" && sameInstallPath(registered, home):
			plan.Marketplace.Action = planActionPreserve
			plan.Marketplace.Detail = "registered at " + home
		case entry.Source == "directory" && loafRegisteredClaudeMarketplace(registered, identity.Name):
			plan.MoveFrom = registered
			plan.Marketplace.Action = planActionUpdate
			plan.Marketplace.ConsentRequired = true
			plan.Marketplace.Detail = fmt.Sprintf("move from %s to %s; the plugin stays installed and enabled where it is", registered, home)
		default:
			if registered == "" || entry.Source != "directory" {
				registered = strings.TrimSpace(entry.Source + " " + registered)
			}
			plan.Marketplace.Action = planActionConflict
			plan.Marketplace.Detail = fmt.Sprintf("marketplace %s comes from %s, which Loaf did not register, so it is left alone; to use Loaf's copy instead, run `claude plugin marketplace remove %s` and then `loaf install --to claude-code`", identity.Name, registered, identity.Name)
			plan.Blocked = true
			blockedBy = "the marketplace conflict"
		}
		break
	}

	plan.Plugin = artifactPlanDecision{ID: "plugin", Kind: "claude-plugin", Destination: identity.PluginID}
	installedVersion := ""
	enabled := false
	for _, plugin := range plugins {
		if plugin.ID != identity.PluginID {
			continue
		}
		plan.Installed = true
		enabled = enabled || plugin.Enabled
		if installedVersion == "" || plugin.Scope == "user" {
			installedVersion = plugin.Version
		}
	}
	plan.Disabled = plan.Installed && !enabled
	switch {
	case plan.Blocked:
		plan.Plugin.Action = planActionNone
		plan.Plugin.Detail = "blocked by " + blockedBy
	case !plan.Installed && upgrade:
		plan.Plugin.Action = planActionNone
		plan.Plugin.Detail = "not installed; run `loaf install --to claude-code`"
	case !plan.Installed:
		plan.Plugin.Action = planActionCreate
		plan.Plugin.Detail = "claude plugin install " + identity.PluginID + " --scope user"
	default:
		plan.Plugin.Action = planActionPreserve
		plan.Plugin.Detail = "installed"
		if installedVersion != "" {
			plan.Plugin.Detail += " (v" + installedVersion + ")"
		}
		if plan.Disabled {
			plan.Plugin.Detail += ", turned off and left off"
		}
	}
	return plan, nil
}

// loafRegisteredClaudeMarketplace reports whether a folder marketplace of
// Loaf's name is one Loaf registered before the fixed folder existed: a source
// checkout or a release folder, both of which carry Loaf's marketplace
// manifest. A folder that no longer exists also counts, because nothing is
// there for the move to disturb.
func loafRegisteredClaudeMarketplace(path, name string) bool {
	if path == "" {
		return false
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return true
	}
	identity, err := readClaudeMarketplaceIdentity(path)
	return err == nil && identity.Name == name
}

// sameInstallPath compares two directory paths as the filesystem sees them, so
// a marketplace registered through a symlinked prefix still matches.
func sameInstallPath(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	normalize := func(path string) string {
		cleaned := filepath.Clean(path)
		if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
			return resolved
		}
		return cleaned
	}
	return normalize(left) == normalize(right)
}

// errClaudeCodeMoveNeedsConsent stops an apply that would move the marketplace
// without an explicit yes.
var errClaudeCodeMoveNeedsConsent = errors.New("moving the Claude Code marketplace needs --yes")

// applyClaudeCodePlugin performs the planned actions: the folder first, then
// the marketplace, then the plugin. Each step leaves a state the next run
// finishes from, and each error says which steps are already done.
func applyClaudeCodePlugin(cli claudePluginCLI, plan claudeCodePluginPlan, allowMove bool) error {
	if plan.Blocked {
		if plan.Folder.Action == planActionConflict {
			return fmt.Errorf("the plugin folder %s %s", plan.Identity.Path, plan.Folder.Detail)
		}
		return errors.New(plan.Marketplace.Detail)
	}
	if plan.MoveFrom != "" && !allowMove {
		return errClaudeCodeMoveNeedsConsent
	}
	home := plan.Identity.Path
	switch plan.Folder.Action {
	case planActionCreate, planActionUpdate:
		if err := syncClaudePluginFolder(plan.source, home, plan.desired); err != nil {
			return fmt.Errorf("the plugin folder %s was not written and Claude Code is unchanged: %w", home, err)
		}
	case planActionPreserve:
		if readClaudePluginFolderMarker(home) != plan.desired {
			if err := writeClaudePluginFolderMarker(home, plan.desired); err != nil {
				return err
			}
		}
	}
	switch plan.Marketplace.Action {
	case planActionCreate, planActionUpdate:
		var before []claudeInstalledPlugin
		if plan.MoveFrom != "" {
			before, _ = readClaudeInstalledPlugins(cli)
		}
		if _, err := cli.run("marketplace", "add", home, "--scope", "user"); err != nil {
			return fmt.Errorf("the plugin folder %s is written, but Claude Code did not register it; run the command again to finish: %w", home, err)
		}
		if plan.MoveFrom != "" {
			if lost := claudePluginScopesLost(cli, plan.Identity.PluginID, before); len(lost) > 0 {
				return fmt.Errorf("marketplace %s now points at %s, but Claude Code no longer has the plugin installed and enabled as before in: %s; restore it with `claude plugin install %s --scope <scope>`", plan.Identity.Name, home, strings.Join(lost, ", "), plan.Identity.PluginID)
			}
		}
	}
	if plan.Plugin.Action == planActionCreate {
		if _, err := cli.run("install", plan.Identity.PluginID, "--scope", "user"); err != nil {
			return fmt.Errorf("marketplace %s is registered at %s, but the plugin is not installed; run the command again to finish: %w", plan.Identity.Name, home, err)
		}
	}
	return nil
}

// claudePluginScopesLost names each scope where the plugin was installed
// before a marketplace move and is now missing or was enabled and no longer is.
func claudePluginScopesLost(cli claudePluginCLI, pluginID string, before []claudeInstalledPlugin) []string {
	after, err := readClaudeInstalledPlugins(cli)
	if err != nil {
		return nil
	}
	now := map[string]bool{}
	for _, plugin := range after {
		if plugin.ID == pluginID {
			now[plugin.Scope] = plugin.Enabled
		}
	}
	var lost []string
	for _, plugin := range before {
		if plugin.ID != pluginID {
			continue
		}
		if enabled, ok := now[plugin.Scope]; !ok || (plugin.Enabled && !enabled) {
			lost = append(lost, plugin.Scope)
		}
	}
	return lost
}

// writeClaudeCodePluginResult reports what an apply did, one line per part
// that the reader needs: the folder, the marketplace, and the plugin.
func writeClaudeCodePluginResult(out io.Writer, plan claudeCodePluginPlan) {
	name := installDisplayName(claudeCodeInstallTarget)
	home := ansiGray(plan.Identity.Path)
	switch plan.Folder.Action {
	case planActionCreate:
		fmt.Fprintf(out, "  %s %s plugin copied to %s\n", ansiGreen("✓"), name, home)
	case planActionUpdate:
		fmt.Fprintf(out, "  %s %s plugin updated at %s; new sessions use it\n", ansiGreen("✓"), name, home)
	case planActionPreserve:
		fmt.Fprintf(out, "  %s %s plugin already current at %s\n", ansiGray("○"), name, home)
	}
	switch {
	case plan.MoveFrom != "":
		fmt.Fprintf(out, "  %s %s marketplace %s moved from %s to %s\n", ansiGreen("✓"), name, plan.Identity.Name, ansiGray(plan.MoveFrom), home)
	case plan.Marketplace.Action == planActionCreate:
		fmt.Fprintf(out, "  %s %s marketplace %s registered at %s\n", ansiGreen("✓"), name, plan.Identity.Name, home)
	}
	switch {
	case plan.Plugin.Action == planActionCreate:
		fmt.Fprintf(out, "  %s %s plugin %s installed\n", ansiGreen("✓"), name, plan.Identity.PluginID)
	case !plan.Installed:
		fmt.Fprintf(out, "  %s %s plugin %s is not installed; run %s\n", ansiGray("○"), name, plan.Identity.PluginID, ansiBold("loaf install --to claude-code"))
	case plan.Disabled:
		fmt.Fprintf(out, "  %s %s plugin %s is turned off in Claude Code and was left off\n", ansiGray("○"), name, plan.Identity.PluginID)
	}
}

// installClaudeCodePlugin is install's Claude Code half. It reports what it
// did in the same shape as the other targets and returns whether Claude Code
// now reads the plugin from the fixed folder.
func (r Runner) installClaudeCodePlugin(out io.Writer, loafRoot string, allowMove bool) (bool, error) {
	cli := r.claudePluginCLI()
	name := installDisplayName(claudeCodeInstallTarget)
	home, err := r.claudeCodePluginHome()
	if err != nil {
		fmt.Fprintf(out, "  %s %s - %v\n", ansiRed("✗"), name, err)
		return false, err
	}
	plan, err := planClaudeCodePlugin(cli, loafRoot, home, false)
	if err != nil {
		fmt.Fprintf(out, "  %s %s - %v\n", ansiRed("✗"), name, err)
		return false, err
	}
	if plan.MoveFrom != "" && !allowMove {
		writeClaudeCodeMoveNeedsConsent(out, plan, "loaf install --to claude-code --yes")
		return false, nil
	}
	if err := applyClaudeCodePlugin(cli, plan, allowMove); err != nil {
		fmt.Fprintf(out, "  %s %s - %v\n", ansiRed("✗"), name, err)
		return false, err
	}
	writeClaudeCodePluginResult(out, plan)
	writeClaudeCodeRuntimeAdvice(out)
	return true, nil
}

// upgradeClaudeCodePlugin is upgrade's Claude Code half: bring the fixed folder
// up to the plugin that ships with this loaf. Upgrade never onboards, so a
// machine with no Loaf marketplace is left alone, and so is a marketplace Loaf
// did not register. Each of those is named with its real reason.
func (r Runner) upgradeClaudeCodePlugin(out io.Writer, loafRoot string, allowMove bool) error {
	cli := r.claudePluginCLI()
	name := installDisplayName(claudeCodeInstallTarget)
	if _, err := readClaudeMarketplaceIdentity(loafRoot); err != nil {
		// A distribution that carries no marketplace manifest never installed a
		// plugin, so there is nothing for upgrade to refresh.
		fmt.Fprintf(out, "  %s %s plugin is not served by this distribution (no marketplace manifest)\n", ansiGray("○"), name)
		return nil
	}
	home, err := r.claudeCodePluginHome()
	if err != nil {
		fmt.Fprintf(out, "  %s %s - %v\n", ansiRed("✗"), name, err)
		return err
	}
	plan, err := planClaudeCodePlugin(cli, loafRoot, home, true)
	if err != nil {
		// Claude Code's state could not be read. Upgrade never onboards, so this
		// is advice rather than a failed target: the content sync stands.
		fmt.Fprintf(out, "  %s %s plugin state could not be read, so nothing was changed (%v)\n", ansiYellow("⚠"), name, err)
		return nil
	}
	switch {
	case !plan.Registered:
		fmt.Fprintf(out, "  %s %s has no Loaf plugin; run %s to set it up\n", ansiGray("○"), name, ansiBold("loaf install --to claude-code"))
		return nil
	case plan.Marketplace.Action == planActionConflict:
		fmt.Fprintf(out, "  %s %s not changed: %s\n", ansiGray("○"), name, plan.Marketplace.Detail)
		return nil
	case plan.MoveFrom != "" && !allowMove:
		writeClaudeCodeMoveNeedsConsent(out, plan, "loaf upgrade --to claude-code --yes")
		return nil
	}
	if err := applyClaudeCodePlugin(cli, plan, allowMove); err != nil {
		fmt.Fprintf(out, "  %s %s - %v\n", ansiRed("✗"), name, err)
		return err
	}
	writeClaudeCodePluginResult(out, plan)
	return nil
}

// writeClaudeCodeMoveNeedsConsent says that nothing changed, where Claude Code
// still reads the plugin from, and the command that moves it.
func writeClaudeCodeMoveNeedsConsent(out io.Writer, plan claudeCodePluginPlan, command string) {
	fmt.Fprintf(out, "  %s %s not changed: it still reads the Loaf plugin from %s; run %s to move it to %s\n", ansiYellow("⚠"), installDisplayName(claudeCodeInstallTarget), ansiGray(plan.MoveFrom), ansiBold(command), ansiGray(plan.Identity.Path))
}

// planClaudeCodeTarget renders the Claude Code half into the dry-run plan.
// include is false when an upgrade plan has nothing to say: Claude Code has no
// marketplace of Loaf's name, so there is nothing to refresh, move or report.
func (r Runner) planClaudeCodeTarget(loafRoot string, upgrade bool, hasClaudeCode bool) (targetDistributionPlan, bool) {
	entry := targetDistributionPlan{Target: claudeCodeInstallTarget, ConfigDir: loafRoot, Artifacts: []artifactPlanDecision{}}
	if !hasClaudeCode {
		entry.Note = "claude CLI not on PATH; install Claude Code first"
		return entry, !upgrade
	}
	home, err := r.claudeCodePluginHome()
	if err != nil {
		entry.Note = err.Error()
		return entry, !upgrade
	}
	entry.ConfigDir = home
	plan, err := planClaudeCodePlugin(r.claudePluginCLI(), loafRoot, home, upgrade)
	if err != nil {
		entry.Note = err.Error()
		return entry, !upgrade
	}
	entry.Installed = plan.Installed
	entry.Blocked = plan.Blocked
	entry.Artifacts = []artifactPlanDecision{plan.Folder, plan.Marketplace, plan.Plugin}
	return entry, !upgrade || plan.Registered
}

// writeClaudeCodeRuntimeAdvice reminds the operator that plugin hooks need a
// loaf on PATH: the plugin carries no executable of its own.
func writeClaudeCodeRuntimeAdvice(out io.Writer) {
	if installCommandExists("loaf") {
		return
	}
	fmt.Fprintf(out, "  %s loaf is not on PATH; install loaf and add it to the PATH available to Claude Code before using the plugin's hooks\n", ansiYellow("⚠"))
}
