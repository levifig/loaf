package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeClaudePluginCLI stands in for `claude plugin ...`: it serves the state a
// test seeds, records every mutating call, and mutates its own state the way
// Claude Code 2.1.332 was observed to, so a second plan sees the first apply.
type fakeClaudePluginCLI struct {
	marketplaces []claudeMarketplaceEntry
	plugins      []claudeInstalledPlugin
	calls        [][]string
	failOn       string
	// dropPluginsOnAdd makes a marketplace re-point uninstall the plugin, which
	// Claude Code does not do today; it proves the move checks rather than trusts.
	dropPluginsOnAdd bool
}

func (f *fakeClaudePluginCLI) run(args ...string) (string, error) {
	joined := strings.Join(args, " ")
	if f.failOn != "" && strings.HasPrefix(joined, f.failOn) {
		return "", errors.New("claude plugin " + joined + ": simulated failure")
	}
	switch {
	case joined == "marketplace list --json":
		body, _ := json.Marshal(f.marketplaces)
		return string(body), nil
	case joined == "list --json":
		body, _ := json.Marshal(f.plugins)
		return string(body), nil
	}
	f.calls = append(f.calls, args)
	switch {
	case len(args) >= 3 && args[0] == "marketplace" && args[1] == "add":
		// Adding a marketplace under a name that exists re-points it and keeps
		// the plugins installed from it.
		entry := claudeMarketplaceEntry{Name: "levifig-loaf", Source: "directory", Path: args[2], InstallLocation: args[2]}
		replaced := false
		for i := range f.marketplaces {
			if f.marketplaces[i].Name == entry.Name {
				f.marketplaces[i] = entry
				replaced = true
			}
		}
		if !replaced {
			f.marketplaces = append(f.marketplaces, entry)
		}
		if f.dropPluginsOnAdd {
			f.plugins = nil
		}
	case len(args) >= 2 && args[0] == "install":
		f.plugins = append(f.plugins, claudeInstalledPlugin{ID: args[1], Version: "9.8.7-test.1", Scope: "user", Enabled: true})
	}
	return "", nil
}

func (f *fakeClaudePluginCLI) mutations() []string {
	var lines []string
	for _, call := range f.calls {
		lines = append(lines, strings.Join(call, " "))
	}
	return lines
}

const claudeFixtureSkill = "plugins/loaf/skills/ship/SKILL.md"

// writeClaudePluginDistribution gives root the two parts the fixed folder
// mirrors: the marketplace manifest and a plugin with one skill.
func writeClaudePluginDistribution(t *testing.T, root, skillText string) {
	t.Helper()
	writeInstallFile(t, filepath.Join(root, ".claude-plugin", "marketplace.json"), `{"name":"levifig-loaf","plugins":[{"name":"loaf","source":"./plugins/loaf"}]}`+"\n")
	writeInstallFile(t, filepath.Join(root, filepath.FromSlash(claudeFixtureSkill)), skillText)
}

func readClaudeFixtureSkill(t *testing.T, folder string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(folder, filepath.FromSlash(claudeFixtureSkill)))
	if err != nil {
		t.Fatalf("read skill in %s: %v", folder, err)
	}
	return string(body)
}

func loafMarketplaceAt(path string) []claudeMarketplaceEntry {
	return []claudeMarketplaceEntry{{Name: "levifig-loaf", Source: "directory", Path: path, InstallLocation: path}}
}

func TestClaudeCodePluginInstallsFromTheFixedFolderOnAFreshMachine(t *testing.T) {
	root := realpath(t, t.TempDir())
	home := filepath.Join(realpath(t, t.TempDir()), "loaf", "claude-code")
	writeClaudePluginDistribution(t, root, "ship v1\n")
	cli := &fakeClaudePluginCLI{}

	plan, err := planClaudeCodePlugin(cli, root, home, false)
	if err != nil {
		t.Fatalf("plan error = %v", err)
	}
	if plan.Identity.PluginID != "loaf@levifig-loaf" || plan.Identity.Path != home {
		t.Fatalf("identity = %#v, want loaf@levifig-loaf at the fixed folder %s", plan.Identity, home)
	}
	if plan.Folder.Action != planActionCreate || plan.Marketplace.Action != planActionCreate || plan.Plugin.Action != planActionCreate || plan.Blocked {
		t.Fatalf("plan = %#v, want create/create/create", plan)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("planning wrote the fixed folder (stat err = %v)", err)
	}
	if err := applyClaudeCodePlugin(cli, plan, false); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	want := []string{"marketplace add " + home + " --scope user", "install loaf@levifig-loaf --scope user"}
	if got := cli.mutations(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("claude calls = %q, want %q", got, want)
	}
	if got := readClaudeFixtureSkill(t, home); got != "ship v1\n" {
		t.Fatalf("fixed folder skill = %q, want the distribution's", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude-plugin", "marketplace.json")); err != nil {
		t.Fatalf("fixed folder has no marketplace manifest: %v", err)
	}

	// The same machine a moment later: nothing to write, add or install.
	again, err := planClaudeCodePlugin(cli, root, home, false)
	if err != nil {
		t.Fatalf("second plan error = %v", err)
	}
	if again.Folder.Action != planActionPreserve || again.Marketplace.Action != planActionPreserve || again.Plugin.Action != planActionPreserve {
		t.Fatalf("second plan = %#v, want preserve throughout", again)
	}
	if err := applyClaudeCodePlugin(cli, again, false); err != nil || len(cli.calls) != 2 {
		t.Fatalf("second apply err=%v calls=%q, want no further mutations", err, cli.mutations())
	}
}

func TestClaudeCodePluginFolderFollowsASecondDistributionAtTheSamePath(t *testing.T) {
	first := realpath(t, t.TempDir())
	second := realpath(t, t.TempDir())
	home := filepath.Join(realpath(t, t.TempDir()), "loaf", "claude-code")
	writeClaudePluginDistribution(t, first, "ship v1\n")
	writeClaudePluginDistribution(t, second, "ship v2\n")
	writeInstallFile(t, filepath.Join(second, "plugins", "loaf", "skills", "added", "SKILL.md"), "new in v2\n")
	writeInstallFile(t, filepath.Join(first, "plugins", "loaf", "skills", "retired", "SKILL.md"), "gone in v2\n")
	cli := &fakeClaudePluginCLI{}

	plan, err := planClaudeCodePlugin(cli, first, home, false)
	if err != nil {
		t.Fatalf("install plan error = %v", err)
	}
	if err := applyClaudeCodePlugin(cli, plan, false); err != nil {
		t.Fatalf("install apply error = %v", err)
	}
	installCalls := len(cli.calls)

	upgrade, err := planClaudeCodePlugin(cli, second, home, true)
	if err != nil {
		t.Fatalf("upgrade plan error = %v", err)
	}
	if upgrade.Folder.Action != planActionUpdate || upgrade.Marketplace.Action != planActionPreserve || upgrade.MoveFrom != "" {
		t.Fatalf("upgrade plan = %#v, want a folder update with the marketplace left where it is", upgrade)
	}
	if err := applyClaudeCodePlugin(cli, upgrade, false); err != nil {
		t.Fatalf("upgrade apply error = %v", err)
	}
	if got := readClaudeFixtureSkill(t, home); got != "ship v2\n" {
		t.Fatalf("fixed folder skill = %q, want the second distribution's", got)
	}
	if _, err := os.Stat(filepath.Join(home, "plugins", "loaf", "skills", "added", "SKILL.md")); err != nil {
		t.Fatalf("a skill added in the second distribution is missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "plugins", "loaf", "skills", "retired")); !os.IsNotExist(err) {
		t.Fatalf("a skill the second distribution dropped is still in the folder (stat err = %v)", err)
	}
	if len(cli.calls) != installCalls {
		t.Fatalf("upgrade called claude %q; the folder sync is the whole update", cli.mutations()[installCalls:])
	}
	if cli.marketplaces[0].Path != home {
		t.Fatalf("registered marketplace path = %s, want it unchanged at %s", cli.marketplaces[0].Path, home)
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(home), ".claude-code.loaf-stage-*"))
	if len(leftovers) != 0 {
		t.Fatalf("staging folders left behind: %q", leftovers)
	}
}

func TestClaudeCodePluginFolderEditedByHandIsAConflictAndIsNotOverwritten(t *testing.T) {
	root := realpath(t, t.TempDir())
	next := realpath(t, t.TempDir())
	home := filepath.Join(realpath(t, t.TempDir()), "loaf", "claude-code")
	writeClaudePluginDistribution(t, root, "ship v1\n")
	writeClaudePluginDistribution(t, next, "ship v2\n")
	cli := &fakeClaudePluginCLI{}
	plan, err := planClaudeCodePlugin(cli, root, home, false)
	if err != nil {
		t.Fatalf("install plan error = %v", err)
	}
	if err := applyClaudeCodePlugin(cli, plan, false); err != nil {
		t.Fatalf("install apply error = %v", err)
	}
	writeInstallFile(t, filepath.Join(home, filepath.FromSlash(claudeFixtureSkill)), "my own ship rules\n")

	upgrade, err := planClaudeCodePlugin(cli, next, home, true)
	if err != nil {
		t.Fatalf("upgrade plan error = %v", err)
	}
	if upgrade.Folder.Action != planActionConflict || !upgrade.Blocked {
		t.Fatalf("upgrade plan = %#v, want a blocked folder conflict", upgrade)
	}
	if err := applyClaudeCodePlugin(cli, upgrade, true); err == nil || !strings.Contains(err.Error(), "edited by hand") {
		t.Fatalf("apply error = %v, want a hand-edit refusal even with --yes", err)
	}
	if got := readClaudeFixtureSkill(t, home); got != "my own ship rules\n" {
		t.Fatalf("hand-edited skill = %q, want it left as written", got)
	}
}

func TestClaudeCodePluginMovesAnEarlierRegistrationOnlyWithConsent(t *testing.T) {
	root := realpath(t, t.TempDir())
	checkout := realpath(t, t.TempDir())
	home := filepath.Join(realpath(t, t.TempDir()), "loaf", "claude-code")
	writeClaudePluginDistribution(t, root, "ship v2\n")
	writeClaudePluginDistribution(t, checkout, "ship v1\n")
	cli := &fakeClaudePluginCLI{
		marketplaces: loafMarketplaceAt(checkout),
		plugins: []claudeInstalledPlugin{
			{ID: "loaf@levifig-loaf", Version: "0.5.0", Scope: "user", Enabled: true},
			{ID: "loaf@levifig-loaf", Version: "0.5.0", Scope: "project", Enabled: false},
		},
	}

	plan, err := planClaudeCodePlugin(cli, root, home, true)
	if err != nil {
		t.Fatalf("plan error = %v", err)
	}
	if plan.MoveFrom != checkout || plan.Marketplace.Action != planActionUpdate || !plan.Marketplace.ConsentRequired || plan.Blocked {
		t.Fatalf("plan = %#v, want a move from %s that needs consent", plan, checkout)
	}
	if !errors.Is(applyClaudeCodePlugin(cli, plan, false), errClaudeCodeMoveNeedsConsent) || len(cli.calls) != 0 {
		t.Fatalf("apply without consent changed Claude Code: %q", cli.mutations())
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("apply without consent wrote the fixed folder (stat err = %v)", err)
	}

	if err := applyClaudeCodePlugin(cli, plan, true); err != nil {
		t.Fatalf("apply with consent error = %v", err)
	}
	if got := cli.mutations(); len(got) != 1 || got[0] != "marketplace add "+home+" --scope user" {
		t.Fatalf("claude calls = %q, want one re-point and no reinstall", got)
	}
	if len(cli.plugins) != 2 || !cli.plugins[0].Enabled || cli.plugins[1].Enabled {
		t.Fatalf("plugins after the move = %#v, want user on and project off as before", cli.plugins)
	}
	if got := readClaudeFixtureSkill(t, home); got != "ship v2\n" {
		t.Fatalf("fixed folder skill = %q, want the running distribution's", got)
	}
	if got := readClaudeFixtureSkill(t, checkout); got != "ship v1\n" {
		t.Fatalf("the earlier location was changed: %q", got)
	}
}

func TestClaudeCodePluginMoveReportsAScopeClaudeCodeDropped(t *testing.T) {
	root := realpath(t, t.TempDir())
	checkout := realpath(t, t.TempDir())
	home := filepath.Join(realpath(t, t.TempDir()), "loaf", "claude-code")
	writeClaudePluginDistribution(t, root, "ship v2\n")
	writeClaudePluginDistribution(t, checkout, "ship v1\n")
	cli := &fakeClaudePluginCLI{
		marketplaces:     loafMarketplaceAt(checkout),
		plugins:          []claudeInstalledPlugin{{ID: "loaf@levifig-loaf", Scope: "project", Enabled: true}},
		dropPluginsOnAdd: true,
	}
	plan, err := planClaudeCodePlugin(cli, root, home, true)
	if err != nil {
		t.Fatalf("plan error = %v", err)
	}
	err = applyClaudeCodePlugin(cli, plan, true)
	if err == nil || !strings.Contains(err.Error(), "project") || !strings.Contains(err.Error(), "claude plugin install loaf@levifig-loaf") {
		t.Fatalf("apply error = %v, want the lost scope and the command that restores it", err)
	}
}

func TestClaudeCodePluginLeavesAMarketplaceLoafDidNotRegisterAlone(t *testing.T) {
	root := realpath(t, t.TempDir())
	home := filepath.Join(realpath(t, t.TempDir()), "loaf", "claude-code")
	elsewhere := realpath(t, t.TempDir())
	writeClaudePluginDistribution(t, root, "ship v1\n")
	for name, entry := range map[string]claudeMarketplaceEntry{
		"from GitHub":                 {Name: "levifig-loaf", Source: "github", InstallLocation: "/elsewhere/levifig-loaf"},
		"a folder with other content": {Name: "levifig-loaf", Source: "directory", Path: elsewhere, InstallLocation: elsewhere},
	} {
		t.Run(name, func(t *testing.T) {
			cli := &fakeClaudePluginCLI{marketplaces: []claudeMarketplaceEntry{entry}}
			plan, err := planClaudeCodePlugin(cli, root, home, false)
			if err != nil {
				t.Fatalf("plan error = %v", err)
			}
			if !plan.Blocked || plan.Marketplace.Action != planActionConflict || plan.Plugin.Action != planActionNone || plan.MoveFrom != "" {
				t.Fatalf("plan = %#v, want a blocked conflict and no move", plan)
			}
			for _, expect := range []string{"Loaf did not register", "claude plugin marketplace remove levifig-loaf", "loaf install --to claude-code"} {
				if !strings.Contains(plan.Marketplace.Detail, expect) {
					t.Fatalf("conflict detail = %q, want %q", plan.Marketplace.Detail, expect)
				}
			}
			if err := applyClaudeCodePlugin(cli, plan, true); err == nil || len(cli.calls) != 0 {
				t.Fatalf("apply err=%v calls=%q, want refusal without mutations even with --yes", err, cli.mutations())
			}
			if _, err := os.Stat(home); !os.IsNotExist(err) {
				t.Fatalf("a refused apply wrote the fixed folder (stat err = %v)", err)
			}
		})
	}
}

func TestClaudeCodePluginInstallFinishesAfterAPartialFailure(t *testing.T) {
	root := realpath(t, t.TempDir())
	home := filepath.Join(realpath(t, t.TempDir()), "loaf", "claude-code")
	writeClaudePluginDistribution(t, root, "ship v1\n")
	cli := &fakeClaudePluginCLI{failOn: "install"}

	plan, err := planClaudeCodePlugin(cli, root, home, false)
	if err != nil {
		t.Fatalf("plan error = %v", err)
	}
	err = applyClaudeCodePlugin(cli, plan, false)
	if err == nil || !strings.Contains(err.Error(), "is registered at "+home) || !strings.Contains(err.Error(), "run the command again") {
		t.Fatalf("apply error = %v, want the state reached and how to finish", err)
	}

	cli.failOn = ""
	cli.calls = nil
	again, err := planClaudeCodePlugin(cli, root, home, false)
	if err != nil {
		t.Fatalf("second plan error = %v", err)
	}
	if err := applyClaudeCodePlugin(cli, again, false); err != nil {
		t.Fatalf("second apply error = %v", err)
	}
	if got := cli.mutations(); len(got) != 1 || got[0] != "install loaf@levifig-loaf --scope user" {
		t.Fatalf("second run calls = %q, want only the step that failed", got)
	}
}

func TestPlanClaudeCodePluginRequiresTheDistributionManifest(t *testing.T) {
	root := realpath(t, t.TempDir())
	if _, err := planClaudeCodePlugin(&fakeClaudePluginCLI{}, root, filepath.Join(root, "home"), false); err == nil || !strings.Contains(err.Error(), "marketplace manifest") {
		t.Fatalf("plan error = %v, want a missing-manifest refusal", err)
	}
}

// installClaudeCodeFixture seeds a distribution root whose Claude Code CLI is a
// stub on PATH (so detection sees it) while the Runner talks to the fake. It
// returns the fixed folder the fixture's isolated data home resolves to.
func installClaudeCodeFixture(t *testing.T) (string, string, *fakeClaudePluginCLI) {
	t.Helper()
	root, _ := setupInstallCommandFixture(t)
	writeClaudePluginDistribution(t, root, "ship v2\n")
	writeInstallFile(t, filepath.Join(root, "bin", "claude"), "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(filepath.Join(root, "bin", "claude"), 0o755); err != nil {
		t.Fatalf("Chmod(claude stub) error = %v", err)
	}
	home, err := Runner{}.claudeCodePluginHome()
	if err != nil {
		t.Fatalf("claudeCodePluginHome error = %v", err)
	}
	if !strings.HasPrefix(home, root) {
		t.Fatalf("fixed folder %s is outside the fixture root %s", home, root)
	}
	return root, home, &fakeClaudePluginCLI{}
}

func TestRunnerInstallToClaudeCodeCopiesThePluginAndRegistersTheFixedFolder(t *testing.T) {
	root, home, cli := installClaudeCodeFixture(t)
	var stdout bytes.Buffer

	err := Runner{Stdout: &stdout, WorkingDir: root, Executable: distributionFixtureExecutable(root), ClaudePluginCLI: cli}.Run([]string{"install", "--to", claudeCodeInstallTarget, "--yes"})
	if err != nil {
		t.Fatalf("install --to claude-code error = %v\n%s", err, stdout.String())
	}
	want := []string{"marketplace add " + home + " --scope user", "install loaf@levifig-loaf --scope user"}
	if got := cli.mutations(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("claude calls = %q, want %q", got, want)
	}
	if got := readClaudeFixtureSkill(t, home); got != "ship v2\n" {
		t.Fatalf("fixed folder skill = %q, want the distribution's", got)
	}
	for _, expect := range []string{"plugin copied to", "marketplace levifig-loaf registered", "plugin loaf@levifig-loaf installed", "Plugin via:"} {
		if !strings.Contains(stdout.String(), expect) {
			t.Fatalf("stdout = %q, want %q", stdout.String(), expect)
		}
	}
	if strings.Contains(stdout.String(), "/plugin marketplace add") {
		t.Fatalf("stdout = %q, must not advertise the manual marketplace path", stdout.String())
	}
}

func TestRunnerInstallToClaudeCodeRefusesWithoutTheClaudeCLI(t *testing.T) {
	root, _ := setupInstallCommandFixture(t)
	writeClaudePluginDistribution(t, root, "ship v2\n")
	var stdout bytes.Buffer

	err := Runner{Stdout: &stdout, WorkingDir: root, Executable: distributionFixtureExecutable(root), ClaudePluginCLI: &fakeClaudePluginCLI{}}.Run([]string{"install", "--to", claudeCodeInstallTarget, "--yes"})
	if err == nil || !strings.Contains(err.Error(), "not on PATH") {
		t.Fatalf("install without claude error = %v, want a PATH refusal\n%s", err, stdout.String())
	}
}

func TestRunnerUpgradeUpdatesTheFixedFolderAndLeavesADisabledPluginOff(t *testing.T) {
	root, home, cli := installClaudeCodeFixture(t)
	earlier := realpath(t, t.TempDir())
	writeClaudePluginDistribution(t, earlier, "ship v1\n")
	seed, err := planClaudeCodePlugin(cli, earlier, home, false)
	if err != nil {
		t.Fatalf("seed plan error = %v", err)
	}
	if err := applyClaudeCodePlugin(cli, seed, false); err != nil {
		t.Fatalf("seed apply error = %v", err)
	}
	cli.plugins[0].Enabled = false
	cli.calls = nil
	var stdout bytes.Buffer

	err = Runner{Stdout: &stdout, WorkingDir: root, Executable: distributionFixtureExecutable(root), ClaudePluginCLI: cli}.Run([]string{"upgrade"})
	if err != nil {
		t.Fatalf("upgrade error = %v\n%s", err, stdout.String())
	}
	if got := readClaudeFixtureSkill(t, home); got != "ship v2\n" {
		t.Fatalf("fixed folder skill = %q, want the upgraded distribution's", got)
	}
	if len(cli.calls) != 0 || cli.plugins[0].Enabled {
		t.Fatalf("upgrade changed Claude Code: calls=%q plugins=%#v", cli.mutations(), cli.plugins)
	}
	for _, expect := range []string{"plugin updated at", "turned off in Claude Code and was left off"} {
		if !strings.Contains(stdout.String(), expect) {
			t.Fatalf("stdout = %q, want %q", stdout.String(), expect)
		}
	}

	// A second upgrade has nothing to do and must not claim otherwise.
	stdout.Reset()
	if err := (Runner{Stdout: &stdout, WorkingDir: root, Executable: distributionFixtureExecutable(root), ClaudePluginCLI: cli}).Run([]string{"upgrade"}); err != nil {
		t.Fatalf("second upgrade error = %v\n%s", err, stdout.String())
	}
	if strings.Contains(stdout.String(), "plugin updated at") || !strings.Contains(stdout.String(), "already current") {
		t.Fatalf("second upgrade stdout = %q, want \"already current\" and no update claim", stdout.String())
	}
}

func TestRunnerUpgradeShowsTheMoveAndAppliesItOnlyWithYes(t *testing.T) {
	root, home, cli := installClaudeCodeFixture(t)
	checkout := realpath(t, t.TempDir())
	writeClaudePluginDistribution(t, checkout, "ship v1\n")
	cli.marketplaces = loafMarketplaceAt(checkout)
	cli.plugins = []claudeInstalledPlugin{{ID: "loaf@levifig-loaf", Version: "0.5.0", Scope: "user", Enabled: true}}
	run := func(args ...string) string {
		t.Helper()
		var stdout bytes.Buffer
		if err := (Runner{Stdout: &stdout, WorkingDir: root, Executable: distributionFixtureExecutable(root), ClaudePluginCLI: cli}).Run(args); err != nil {
			t.Fatalf("%q error = %v\n%s", args, err, stdout.String())
		}
		return stdout.String()
	}

	dryRun := run("upgrade", "--dry-run")
	for _, expect := range []string{"move from " + checkout, "needs --yes"} {
		if !strings.Contains(dryRun, expect) {
			t.Fatalf("dry run = %q, want %q", dryRun, expect)
		}
	}
	plain := run("upgrade")
	if !strings.Contains(plain, "still reads the Loaf plugin from") || !strings.Contains(plain, "loaf upgrade --to claude-code --yes") {
		t.Fatalf("upgrade without --yes = %q, want where it reads from and the command that moves it", plain)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) || len(cli.calls) != 0 {
		t.Fatalf("dry run or plain upgrade changed something: stat err=%v calls=%q", err, cli.mutations())
	}

	moved := run("upgrade", "--yes")
	if got := cli.mutations(); len(got) != 1 || got[0] != "marketplace add "+home+" --scope user" {
		t.Fatalf("claude calls = %q, want one re-point", got)
	}
	if !strings.Contains(moved, "moved from") || readClaudeFixtureSkill(t, home) != "ship v2\n" {
		t.Fatalf("upgrade --yes = %q, want the move reported and the folder written", moved)
	}
}

func TestRunnerUpgradeNamesWhyClaudeCodeWasNotChanged(t *testing.T) {
	for name, tc := range map[string]struct {
		marketplaces []claudeMarketplaceEntry
		want         string
	}{
		"never set up": {want: "has no Loaf plugin"},
		"marketplace from GitHub": {
			marketplaces: []claudeMarketplaceEntry{{Name: "levifig-loaf", Source: "github", InstallLocation: "/elsewhere"}},
			want:         "Loaf did not register",
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, home, cli := installClaudeCodeFixture(t)
			cli.marketplaces = tc.marketplaces
			var stdout bytes.Buffer

			err := Runner{Stdout: &stdout, WorkingDir: root, Executable: distributionFixtureExecutable(root), ClaudePluginCLI: cli}.Run([]string{"upgrade"})
			if err != nil {
				t.Fatalf("upgrade error = %v\n%s", err, stdout.String())
			}
			if _, statErr := os.Stat(home); len(cli.calls) != 0 || !os.IsNotExist(statErr) {
				t.Fatalf("upgrade changed something: calls=%q stat err=%v", cli.mutations(), statErr)
			}
			if !strings.Contains(stdout.String(), tc.want) || strings.Contains(stdout.String(), "updated at") {
				t.Fatalf("stdout = %q, want %q and no update claim", stdout.String(), tc.want)
			}
		})
	}
}

func TestPlanClaudeCodeTargetRendersIntoTheDryRunPlan(t *testing.T) {
	root, home, cli := installClaudeCodeFixture(t)
	runner := Runner{ClaudePluginCLI: cli}

	entry, include := runner.planClaudeCodeTarget(root, false, true)
	if !include || entry.Target != claudeCodeInstallTarget || entry.ConfigDir != home || len(entry.Artifacts) != 3 || entry.Artifacts[0].Action != planActionCreate {
		t.Fatalf("install plan entry = %#v include=%t, want folder, marketplace and plugin at %s", entry, include, home)
	}
	if _, include := runner.planClaudeCodeTarget(root, true, true); include {
		t.Fatal("upgrade plan included Claude Code on a machine that never set the plugin up")
	}
	entry, include = runner.planClaudeCodeTarget(root, false, false)
	if !include || !strings.Contains(entry.Note, "not on PATH") {
		t.Fatalf("plan entry without claude = %#v include=%t, want a PATH note", entry, include)
	}
	if _, err := os.Stat(home); len(cli.calls) != 0 || !os.IsNotExist(err) {
		t.Fatalf("planning changed something: calls=%q stat err=%v", cli.mutations(), err)
	}
}
