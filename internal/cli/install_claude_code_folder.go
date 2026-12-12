package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/levifig/loaf/internal/state"
)

// Claude Code reads the Loaf plugin from one folder under Loaf's data
// directory. The folder is a copy of the marketplace manifest and plugin that
// ship with the running loaf, so its path is the same for a release install and
// a source checkout and does not change between versions. Claude Code loads a
// plugin from a folder marketplace in place, so replacing the folder's content
// is the whole update: no plugin version has to change.
//
// It is a copy rather than a link because a development build rewrites
// plugins/ in place, possibly while a session is reading it.

// claudePluginFolderMarker records the digest of the content Loaf last wrote,
// which is how a later run tells its own earlier copy from a hand edit.
const claudePluginFolderMarker = ".loaf-plugin-folder.json"

// claudePluginFolderParts are the distribution paths the folder mirrors.
var claudePluginFolderParts = []string{".claude-plugin", "plugins"}

func (r Runner) claudeCodePluginHome() (string, error) {
	return state.PathResolver{StateHome: r.StateHome}.ClaudeCodePluginDir()
}

// claudePluginTreeDigest hashes relative paths and file contents under root.
// With only set it covers just those subtrees; otherwise the whole folder
// except Loaf's marker. Both forms produce the same digest for the same
// content, so a distribution and its copy compare directly.
func claudePluginTreeDigest(root string, only []string) (string, error) {
	hash := sha256.New()
	walk := func(start string) error {
		return filepath.WalkDir(start, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if rel == claudePluginFolderMarker || entry.Name() == ".DS_Store" {
				return nil
			}
			info, err := os.Lstat(path)
			if err != nil {
				return err
			}
			if info.IsDir() {
				return nil
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%s is not a regular file", path)
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(body)
			fmt.Fprintf(hash, "%s\x00%s\n", filepath.ToSlash(rel), hex.EncodeToString(sum[:]))
			return nil
		})
	}
	if only == nil {
		if err := walk(root); err != nil {
			return "", err
		}
	}
	for _, part := range only {
		if err := walk(filepath.Join(root, part)); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func readClaudePluginFolderMarker(home string) string {
	body, err := os.ReadFile(filepath.Join(home, claudePluginFolderMarker))
	if err != nil {
		return ""
	}
	var marker struct {
		Digest string `json:"digest"`
	}
	if json.Unmarshal(body, &marker) != nil {
		return ""
	}
	return marker.Digest
}

func writeClaudePluginFolderMarker(home, digest string) error {
	body, err := json.Marshal(map[string]string{"digest": digest})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(home, claudePluginFolderMarker), append(body, '\n'), 0o644)
}

// planClaudePluginFolder decides, without writing, what the fixed folder needs
// and returns the digest of the content that ships with this loaf. A folder
// whose content matches neither that digest nor what Loaf last wrote was edited
// by hand or was never Loaf's, and is a conflict rather than something to
// overwrite.
func planClaudePluginFolder(loafRoot, home string) (artifactPlanDecision, string, error) {
	decision := artifactPlanDecision{ID: "folder", Kind: "claude-plugin-folder", Destination: home}
	for _, part := range claudePluginFolderParts {
		if !dirExistsForInstall(filepath.Join(loafRoot, part)) {
			return decision, "", fmt.Errorf("this Loaf distribution has no Claude Code plugin content at %s", filepath.Join(loafRoot, part))
		}
	}
	desired, err := claudePluginTreeDigest(loafRoot, claudePluginFolderParts)
	if err != nil {
		return decision, "", err
	}
	decision.DesiredSHA256 = desired

	info, err := os.Lstat(home)
	if os.IsNotExist(err) {
		decision.Action = planActionCreate
		decision.Detail = "copy the plugin that ships with this loaf"
		return decision, desired, nil
	}
	if err != nil {
		return decision, "", err
	}
	if !info.IsDir() {
		decision.Action = planActionConflict
		decision.Detail = "is not a folder; move it aside to let Loaf write the plugin there"
		return decision, desired, nil
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		return decision, "", err
	}
	if len(entries) == 0 {
		decision.Action = planActionCreate
		decision.Detail = "copy the plugin that ships with this loaf"
		return decision, desired, nil
	}
	live, err := claudePluginTreeDigest(home, nil)
	if err != nil {
		decision.Action = planActionConflict
		decision.Detail = fmt.Sprintf("holds something Loaf did not write (%v); move it aside to let Loaf write the plugin there", err)
		return decision, desired, nil
	}
	decision.LiveSHA256 = live
	switch {
	case live == desired:
		decision.Action = planActionPreserve
		decision.Detail = "matches the plugin that ships with this loaf"
	case live == readClaudePluginFolderMarker(home):
		decision.Action = planActionUpdate
		decision.Detail = "replace with the plugin that ships with this loaf"
	default:
		decision.Action = planActionConflict
		decision.Detail = "was edited by hand or was not written by Loaf; move it aside to let Loaf write the plugin there"
	}
	return decision, desired, nil
}

// syncClaudePluginFolder replaces the fixed folder with the distribution's
// plugin. It builds the copy beside the folder and swaps it in, so a failed
// copy leaves the folder Claude Code reads as it was.
func syncClaudePluginFolder(loafRoot, home, desired string) error {
	parent := filepath.Dir(home)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, "."+filepath.Base(home)+".loaf-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	for _, part := range claudePluginFolderParts {
		if err := copyDirContentsForInstall(filepath.Join(loafRoot, part), filepath.Join(stage, part)); err != nil {
			return err
		}
	}
	staged, err := claudePluginTreeDigest(stage, nil)
	if err != nil {
		return err
	}
	if staged != desired {
		return fmt.Errorf("the plugin under %s changed while it was being copied; run the command again", loafRoot)
	}
	if err := writeClaudePluginFolderMarker(stage, desired); err != nil {
		return err
	}
	previous := stage + ".previous"
	hadPrevious := false
	if _, err := os.Lstat(home); err == nil {
		if err := os.Rename(home, previous); err != nil {
			return err
		}
		hadPrevious = true
	}
	if err := os.Rename(stage, home); err != nil {
		if hadPrevious {
			if restoreErr := os.Rename(previous, home); restoreErr != nil {
				return fmt.Errorf("%w; the earlier plugin folder is at %s", err, previous)
			}
		}
		return err
	}
	if hadPrevious {
		return os.RemoveAll(previous)
	}
	return nil
}
