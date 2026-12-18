// Package config loads gojo's own settings: backend binaries, the discovered
// repository, AI, keybindings, and theme.
package config

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"gojo/internal/ai"
	"gojo/internal/vcs"
)

// Config holds resolved runtime configuration.
type Config struct {
	JJPath     string
	ButterPath string
	Backend    vcs.Backend
	RepoRoot   string

	// AI configuration — an OpenAI-compatible API (default) or Codex CLI.
	// AIProvider is "api" (also when empty) or "codex".
	// AIAPIKey is the bearer token, AIBaseURL is the API root (defaults to
	// OpenRouter), AIModel is the model name (empty uses Codex's own default
	// for the codex provider, DefaultAIModel for the API provider).
	AIProvider   string
	AIAPIKey     string
	AIBaseURL    string
	AIModel      string
	CommitPrompt string

	// Keymap carries keybinding overrides keyed by "<context>.<action>"
	// (e.g. "log.down") with comma-separated key names as values. It is
	// populated from the [keymap] section of gojo.toml (or
	// [tools.gojo.keymap] in jj's config.toml) and consumed by the ui
	// package. An empty value unbinds the action.
	Keymap map[string]string

	// Theme is the selected color scheme id ("gojo", "terminal", "dracula",
	// a custom theme from ~/.config/gojo/themes, …). Empty = default theme.
	Theme string
}

// AI returns the AI describe settings.
func (c Config) AI() ai.Settings {
	return ai.Settings{
		Provider:     c.AIProvider,
		APIKey:       c.AIAPIKey,
		BaseURL:      c.AIBaseURL,
		Model:        c.AIModel,
		CommitPrompt: c.CommitPrompt,
	}
}

// applyTOMLConfig parses a minimal subset of TOML, optionally restricted to a
// single section (e.g. "tools.gojo"). Only the keys gojo cares about are read.
// Keybindings are collected from a "<section>.keymap" sub-section (or the
// top-level [keymap] section when section is "") into cfg.Keymap.
func applyTOMLConfig(cfg *Config, raw string, section string) {
	inSection := section == "" // no section filter → parse all top-level lines
	keymapSection := section + ".keymap"
	if section == "" {
		keymapSection = "keymap"
	}
	inKeymap := false

	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		// Section header like [tools.gojo]
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			name := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			inSection = name == section
			inKeymap = name == keymapSection
			continue
		}

		if !inSection && !inKeymap {
			continue
		}

		eq := strings.Index(trimmed, "=")
		if eq < 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:eq])
		val := strings.TrimSpace(trimmed[eq+1:])
		// Strip inline comments and matching quotes. TOML allows `# comment`
		// after a value; the old code only stripped quotes when the entire
		// remainder was quoted, so `key = "value" # comment` left the quote
		// and comment baked into the value.
		switch {
		case strings.HasPrefix(val, `"`):
			if end := strings.Index(val[1:], `"`); end >= 0 {
				val = val[1 : 1+end]
			}
		case strings.HasPrefix(val, `'`):
			if end := strings.Index(val[1:], `'`); end >= 0 {
				val = val[1 : 1+end]
			}
		default:
			if hash := strings.Index(val, "#"); hash >= 0 {
				val = strings.TrimSpace(val[:hash])
			}
		}

		if inKeymap {
			// Keybinding override: "log.down" = "j,down" etc. Quoted key
			// names (TOML dotted keys) are unwrapped by the quote stripping
			// above; the map key is used verbatim by the ui keymap.
			if cfg.Keymap == nil {
				cfg.Keymap = map[string]string{}
			}
			cfg.Keymap[key] = val
			continue
		}

		switch key {
		case "ai_provider":
			cfg.AIProvider = val
		case "ai_api_key", "openrouter_api_key":
			cfg.AIAPIKey = val
		case "ai_base_url", "openrouter_base_url":
			cfg.AIBaseURL = val
		case "ai_model", "openrouter_model":
			cfg.AIModel = val
		case "commit_prompt":
			cfg.CommitPrompt = val
		case "theme":
			cfg.Theme = val
		}
	}
}

// LoadConfig resolves the jj and butter binaries, the repo root and its
// backend, and overlays config from ~/.config/jj/config.toml ([tools.gojo])
// then ~/.config/gojo/gojo.toml. Only the repository's own backend binary is
// required. When only the repo-root discovery fails, the returned Config
// still carries the binary paths so the caller can create a repository.
func LoadConfig() (Config, error) {
	jjPath, _ := exec.LookPath("jj")
	butterPath, _ := exec.LookPath("butter")
	if jjPath == "" && butterPath == "" {
		return Config{}, errors.New("neither jj nor butter found in PATH")
	}

	cfg := Config{JJPath: jjPath, ButterPath: butterPath}

	home, _ := os.UserHomeDir()

	// 1. jj user config [tools.gojo] (lower priority)
	if home != "" {
		if raw, err := os.ReadFile(filepath.Join(home, ".config", "jj", "config.toml")); err == nil {
			applyTOMLConfig(&cfg, string(raw), "tools.gojo")
		}
	}

	// 2. standalone gojo config (higher priority, overrides jj config)
	if raw, err := os.ReadFile(ConfigPath()); err == nil {
		applyTOMLConfig(&cfg, string(raw), "")
	}

	// Repo discovery happens last so user-level config (key bindings, AI
	// keys) still loads when gojo starts outside a repo and shows the boot
	// init prompt.
	cwd, err := os.Getwd()
	if err != nil {
		return cfg, err
	}
	repoRoot, backend, err := vcs.FindRoot(cwd)
	if err != nil {
		return cfg, err
	}
	cfg.RepoRoot = repoRoot
	cfg.Backend = backend

	if backend == vcs.JJ && jjPath == "" {
		return cfg, errors.New("jj not found in PATH")
	}
	if backend == vcs.Butter && butterPath == "" {
		return cfg, errors.New("butter not found in PATH")
	}

	return cfg, nil
}

// ConfigDir returns the gojo configuration directory ~/.config/gojo
// ("" when the home directory can't be determined).
func ConfigDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "gojo")
}

// ConfigPath returns the standalone gojo config file
// ~/.config/gojo/gojo.toml ("" when the home directory can't be determined).
func ConfigPath() string {
	if dir := ConfigDir(); dir != "" {
		return filepath.Join(dir, "gojo.toml")
	}
	return ""
}

// ThemesDir returns the custom theme directory ~/.config/gojo/themes.
func ThemesDir() string {
	if dir := ConfigDir(); dir != "" {
		return filepath.Join(dir, "themes")
	}
	return ""
}

// SaveTheme sets theme = "<id>" at the top level of the standalone gojo
// config, preserving everything else in the file. The directory and file are
// created when missing. The line is inserted before the first [section]
// (top-level keys must precede sections in TOML) or appended at the end.
func SaveTheme(id string) error {
	path := ConfigPath()
	if path == "" {
		return errors.New("no home directory")
	}
	raw, _ := os.ReadFile(path) // missing file is fine

	want := "theme = \"" + tomlStringEscape(id) + "\""
	lines := strings.Split(string(raw), "\n")
	var out []string
	replaced, wrote := false, false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			// First section header: any not-yet-written theme key goes above it.
			if !replaced && !wrote {
				out = append(out, want)
				wrote = true
			}
			out = append(out, line)
			continue
		}
		// Replace an existing top-level theme key (only before any section).
		if !wrote && !replaced && !strings.HasPrefix(trimmed, "#") {
			if eq := strings.Index(trimmed, "="); eq > 0 {
				if strings.TrimSpace(trimmed[:eq]) == "theme" {
					out = append(out, want)
					replaced = true
					continue
				}
			}
		}
		out = append(out, line)
	}
	if !replaced && !wrote {
		// No sections, no existing key — append after trailing content.
		if n := len(out); n > 0 && out[n-1] == "" {
			out = out[:n-1]
		}
		out = append(out, want, "")
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(strings.Join(out, "\n")), 0o644)
}

// tomlStringEscape escapes a string for a double-quoted TOML value.
func tomlStringEscape(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}
