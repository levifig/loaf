package cli

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// mergeStrategies are the pull request landing methods a project can select
// with git.merge_strategy in .agents/loaf.json. The names match the
// `gh pr merge --squash|--merge|--rebase` flags. When the field is unset, the
// git-workflow skill defines the fallback; Loaf does not write a default.
var mergeStrategies = []string{"squash", "merge", "rebase"}

// landingModes are the ways a project lands work, selected with git.landing in
// .agents/loaf.json: "branch" lands a branch through a pull request, and
// "trunk" commits on the default branch and pushes it. An unset field behaves
// as "branch"; Loaf does not write a default.
var landingModes = []string{"branch", "trunk"}

const landingTrunk = "trunk"

// configuredMergeStrategy returns the project's valid git.merge_strategy, or ""
// when it is unset, invalid, or unreadable. Callers phrase guidance neutrally
// for "" rather than assuming squash; `loaf config check` reports invalid values.
func configuredMergeStrategy(root string) string {
	return configuredGitSetting(root, "merge_strategy", mergeStrategies)
}

// configuredLanding returns the project's valid git.landing, or "" when it is
// unset, invalid, or unreadable. Callers treat "" as the branch flow, so an
// unreadable config never loosens a check.
func configuredLanding(root string) string {
	return configuredGitSetting(root, "landing", landingModes)
}

func configuredGitSetting(root string, key string, allowed []string) string {
	body, err := readRegularFile(filepath.Join(root, ".agents", "loaf.json"), projectFileReadLimit)
	if err != nil {
		return ""
	}
	// Decode into a map and look the section up by its exact key, as
	// validateGitConfig does. A struct field would also match "Git", a key
	// `loaf config check` never validates.
	var config map[string]any
	if err := json.Unmarshal(body, &config); err != nil {
		return ""
	}
	section, _ := config["git"].(map[string]any)
	value, ok := section[key].(string)
	if !ok || !slices.Contains(allowed, value) {
		return ""
	}
	return value
}

// validateGitConfig checks the optional git section of .agents/loaf.json.
func validateGitConfig(config map[string]any, errors *[]string) {
	raw, exists := config["git"]
	if !exists {
		return
	}
	section, ok := raw.(map[string]any)
	if !ok {
		*errors = append(*errors, "git must be an object")
		return
	}
	for _, setting := range []struct {
		key     string
		allowed []string
	}{
		{"merge_strategy", mergeStrategies},
		{"landing", landingModes},
	} {
		value, exists := section[setting.key]
		if !exists {
			continue
		}
		if text, ok := value.(string); !ok || !slices.Contains(setting.allowed, text) {
			*errors = append(*errors, fmt.Sprintf("git.%s must be one of %s", setting.key, strings.Join(setting.allowed, ", ")))
		}
	}
}
