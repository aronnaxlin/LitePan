package builtin

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

//go:embed skills/litepan/SKILL.md skills/litepan/references/*.md
var embeddedSkills embed.FS

const skillStubMarker = "<!-- litepan-skill-stub -->"

const skillStubContent = `---
name: litepan
description: Operate a 115 cloud media library via the built-in litepan CLI—search and acquire releases, transfer 115 shares, triage incoming files, resolve TMDB identity, organize and undo changes, generate STRM and metadata, refresh Emby, manage RSS anime subscriptions, and upload local files.
---

` + skillStubMarker + `

# LitePan Built-In CLI

This is a thin stub kept in sync with the installed ` + "`litepan`" + ` binary.
Read the authoritative skill directly from the binary before planning or running commands:

` + "```bash" + `
litepan --skill                  # Main skill and workflow index
litepan skill list               # List all embedded reference docs
litepan --skill organize         # Triage, TMDB traps, plan schema, doctor kinds
litepan --skill publish          # Targeted task publish, bindings, STRM, scrape, Emby
litepan --skill sources          # Source plugins, anime fetcher, 115 shares, offline
litepan --skill subscription     # Mikan RSS anime subscriptions
litepan --skill upload           # Streaming local uploads and subtitles
litepan --skill quirks           # 115 and LitePan operational edge cases
litepan --skill local-env        # Host-local library paths and task IDs
` + "```" + `
`

type skillRefInfo struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	Source  string `json:"source"`
	Exists  bool   `json:"exists"`
}

func expandHome(p string) string {
	if p == "" {
		return p
	}
	if p == "~" {
		if h, err := os.UserHomeDir(); err == nil {
			return h
		}
		return p
	}
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

func firstSummaryLine(content string) string {
	lines := strings.Split(content, "\n")
	inFrontmatter := false
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if i == 0 && line == "---" {
			inFrontmatter = true
			continue
		}
		if inFrontmatter {
			if line == "---" {
				inFrontmatter = false
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "<!--") {
			continue
		}
		return line
	}
	return ""
}

func listSkillReferences() []skillRefInfo {
	localPath := filepath.Join(cliConfigDir(), "local-env.md")
	_, localErr := os.Stat(localPath)
	out := []skillRefInfo{
		{
			Name:    "local-env",
			Summary: "Host-local library paths, staging dir, and task IDs (" + localPath + ")",
			Source:  "local",
			Exists:  localErr == nil,
		},
	}

	entries, err := fs.ReadDir(embeddedSkills, "skills/litepan/references")
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".md")
		if name == "local-env.example" {
			continue
		}
		raw, _ := embeddedSkills.ReadFile(path.Join("skills/litepan/references", e.Name()))
		out = append(out, skillRefInfo{
			Name:    name,
			Summary: firstSummaryLine(string(raw)),
			Source:  "embedded",
			Exists:  true,
		})
	}
	sort.Slice(out[1:], func(i, j int) bool { return out[i+1].Name < out[j+1].Name })
	return out
}

func readSkill(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		b, err := embeddedSkills.ReadFile("skills/litepan/SKILL.md")
		return string(b), err
	}
	clean := strings.TrimSuffix(ref, ".md")
	if strings.Contains(clean, "/") || strings.Contains(clean, "\\") || strings.Contains(clean, "..") {
		return "", fmt.Errorf("invalid skill reference: %s", ref)
	}
	if clean == "local-env" {
		localPath := filepath.Join(cliConfigDir(), "local-env.md")
		if b, err := os.ReadFile(localPath); err == nil {
			return string(b), nil
		}
		example, _ := embeddedSkills.ReadFile("skills/litepan/references/local-env.example.md")
		return fmt.Sprintf("<!-- No local-env.md found at %s. Create it using the template below. -->\n\n%s", localPath, string(example)), nil
	}
	b, err := embeddedSkills.ReadFile("skills/litepan/references/" + clean + ".md")
	if err != nil {
		var names []string
		for _, r := range listSkillReferences() {
			names = append(names, r.Name)
		}
		return "", fmt.Errorf("unknown skill reference %q (available: %s)", ref, strings.Join(names, ", "))
	}
	return string(b), nil
}

func writeEmbeddedSkillTree(dst string) error {
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	return fs.WalkDir(embeddedSkills, "skills/litepan", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(p, "skills/litepan")
		rel = strings.TrimPrefix(rel, "/")
		target := dst
		if rel != "" {
			target = filepath.Join(dst, filepath.FromSlash(rel))
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := embeddedSkills.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

func skillDirMatchesEmbedded(dir string) bool {
	matched := true
	_ = fs.WalkDir(embeddedSkills, "skills/litepan", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel := strings.TrimPrefix(p, "skills/litepan/")
		want, err := embeddedSkills.ReadFile(p)
		if err != nil {
			matched = false
			return nil
		}
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil || !bytes.Equal(want, got) {
			matched = false
		}
		return nil
	})
	return matched
}

func skillInstall(targetRoot string, stub, force bool) (map[string]any, error) {
	if strings.TrimSpace(targetRoot) == "" {
		targetRoot = "~/.agents/skills"
	}
	root := expandHome(strings.TrimSpace(targetRoot))
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create skill root %s: %w", root, err)
	}
	dest := filepath.Join(root, "litepan")

	var backupPath string
	if info, err := os.Lstat(dest); err == nil {
		if !force {
			return nil, fmt.Errorf("skill already exists at %s; re-run with --force to back up and replace", dest)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if prev, rerr := os.Readlink(dest); rerr == nil {
				backupPath = "symlink:" + prev
			}
			if err := os.Remove(dest); err != nil {
				return nil, fmt.Errorf("failed to remove existing symlink %s: %w", dest, err)
			}
		} else {
			backupDir := filepath.Join(cliConfigDir(), "skill-backups")
			if err := os.MkdirAll(backupDir, 0o700); err != nil {
				return nil, err
			}
			backupPath = filepath.Join(backupDir, "litepan-"+time.Now().Format("20060102-150405"))
			if err := os.Rename(dest, backupPath); err != nil {
				return nil, fmt.Errorf("failed to back up %s: %w", dest, err)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	if stub {
		if err := os.MkdirAll(dest, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dest, "SKILL.md"), []byte(skillStubContent), 0o644); err != nil {
			return nil, err
		}
		out := map[string]any{"installed": true, "mode": "stub", "path": dest}
		if backupPath != "" {
			out["backup"] = backupPath
		}
		return out, nil
	}

	canonical := filepath.Join(cliConfigDir(), "skill-canonical", "litepan")
	if err := writeEmbeddedSkillTree(canonical); err != nil {
		return nil, fmt.Errorf("failed to write canonical skill tree: %w", err)
	}
	mode := "symlink"
	if err := os.Symlink(canonical, dest); err != nil {
		// Fall back to direct copy on systems without symlink support.
		if cerr := writeEmbeddedSkillTree(dest); cerr != nil {
			return nil, fmt.Errorf("failed to install skill at %s: %w", dest, cerr)
		}
		mode = "copy"
	}
	out := map[string]any{
		"installed": true,
		"mode":      mode,
		"path":      dest,
		"canonical": canonical,
	}
	if backupPath != "" {
		out["backup"] = backupPath
	}
	return out, nil
}

func defaultSkillRoots() []string {
	return []string{
		"~/.claude/skills",
		"~/.pi/agent/skills",
		"~/.agents/skills",
		"~/.codex/skills",
		"~/.hermes/skills",
	}
}

func skillStatus(roots []string) map[string]any {
	if len(roots) == 0 {
		roots = defaultSkillRoots()
	}
	canonical := filepath.Join(cliConfigDir(), "skill-canonical", "litepan")
	entries := []map[string]any{}
	allOK := true

	for _, rawRoot := range roots {
		root := expandHome(strings.TrimSpace(rawRoot))
		dest := filepath.Join(root, "litepan")
		info, err := os.Lstat(dest)
		if err != nil {
			continue
		}
		entry := map[string]any{"path": dest}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			entry["kind"] = "symlink"
			target, rerr := os.Readlink(dest)
			if rerr != nil {
				entry["state"] = "broken"
				entry["detail"] = rerr.Error()
				allOK = false
				break
			}
			entry["target"] = target
			resolved := target
			if !filepath.IsAbs(resolved) {
				resolved = filepath.Join(filepath.Dir(dest), resolved)
			}
			if _, serr := os.Stat(resolved); serr != nil {
				entry["state"] = "broken"
				entry["detail"] = "symlink target does not exist"
				allOK = false
			} else if skillDirMatchesEmbedded(resolved) {
				entry["state"] = "ok"
			} else if filepath.Clean(resolved) == filepath.Clean(canonical) {
				entry["state"] = "stale"
				entry["detail"] = "canonical skill differs from current binary; re-run litepan skill install --force"
				allOK = false
			} else {
				entry["state"] = "forked"
				entry["detail"] = "symlink points outside canonical tree with differing content"
				allOK = false
			}

		case info.IsDir():
			skillMD, rerr := os.ReadFile(filepath.Join(dest, "SKILL.md"))
			if rerr != nil {
				entry["kind"] = "dir"
				entry["state"] = "broken"
				entry["detail"] = "missing SKILL.md"
				allOK = false
				break
			}
			if string(skillMD) == skillStubContent {
				entry["kind"] = "stub"
				entry["state"] = "ok"
			} else if strings.Contains(string(skillMD), skillStubMarker) {
				entry["kind"] = "stub"
				entry["state"] = "stale"
				entry["detail"] = "stub differs from current binary; re-run litepan skill install --stub --force"
				allOK = false
			} else if skillDirMatchesEmbedded(dest) {
				entry["kind"] = "copy"
				entry["state"] = "ok"
			} else {
				entry["kind"] = "copy"
				entry["state"] = "forked"
				entry["detail"] = "local copy differs from embedded skill"
				allOK = false
			}

		default:
			entry["kind"] = "file"
			entry["state"] = "broken"
			entry["detail"] = "expected a skill directory or symlink"
			allOK = false
		}
		entries = append(entries, entry)
	}

	return map[string]any{
		"ok":            allOK,
		"count":         len(entries),
		"canonical":     canonical,
		"installations": entries,
	}
}
