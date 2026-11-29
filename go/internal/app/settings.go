// Package app is Beacon's backend: it wires the engine, every provider, scripts, workflows and
// extensions to the user's data folder. It has no GUI dependency (the desktop shell drives it).
package app

import (
	"errors"
	"path/filepath"
	"regexp"
	"runtime"

	"beacon/internal/jsonstore"
)

type Settings struct {
	Hotkey     string `json:"hotkey"`
	HideOnBlur bool   `json:"hideOnBlur"`
	Theme      string `json:"theme"` // system | dark | light
	Accent     string `json:"accent"`
	// Glass is the transparent window. Linux defaults to a solid surface unless enabled.
	Glass           bool   `json:"glass"`
	Onboarded       bool   `json:"onboarded"` // first-run setup finished (or skipped)
	HighContrast    bool   `json:"highContrast"`
	ClipboardPaused bool   `json:"clipboardPaused"`
	LaunchAtLogin   bool   `json:"launchAtLogin"`
	Display         string `json:"display"` // cursor | primary
}

func DefaultSettings() Settings {
	return Settings{Hotkey: "Alt+Space", HideOnBlur: true, Theme: "system", Accent: "#7c8cff", Glass: runtime.GOOS != "linux", Display: "cursor"}
}

var accentRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func ValidateSettings(s *Settings) error {
	switch {
	case s.Hotkey == "":
		return errors.New("hotkey: required")
	case s.Theme != "system" && s.Theme != "dark" && s.Theme != "light":
		return errors.New("theme: must be system, dark or light")
	case !accentRe.MatchString(s.Accent):
		return errors.New("accent: must be #rrggbb")
	case s.Display != "cursor" && s.Display != "primary":
		return errors.New("display: must be cursor or primary")
	}
	return nil
}

func SettingsFile(dataDir string) *jsonstore.File[Settings] {
	return jsonstore.New(jsonstore.Options[Settings]{Path: filepath.Join(dataDir, "config", "settings.json"),
		Defaults: DefaultSettings, Validate: ValidateSettings, Version: 1})
}
