package config

import (
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
)

func (c *Config) personalSettings(t telegramFileConfig) error {
	if !t.PersonalChat {
		if t.SpeechCommand != "" || t.StickerDir != "" || t.ActivityCommand != "" || t.PanelURL != "" {
			return errors.New("personal chat features require telegram.personal_chat = true")
		}
		return nil
	}
	if len(c.AllowedUsers) != 1 || len(c.AllowedChats) != 1 || c.AllowedUsers[0] <= 0 || c.AllowedUsers[0] != c.AllowedChats[0] {
		return errors.New("personal chat requires exactly one positive owner ID in both allowlists")
	}
	for _, path := range []string{t.SpeechCommand, t.ActivityCommand} {
		if path == "" {
			continue
		}
		if _, err := exec.LookPath(path); err != nil || !filepath.IsAbs(path) {
			return errors.New("personal chat commands must be absolute executable paths")
		}
	}
	if t.StickerDir != "" {
		info, err := os.Stat(t.StickerDir)
		if err != nil || !info.IsDir() || !filepath.IsAbs(t.StickerDir) {
			return errors.New("telegram.sticker_dir must be an existing absolute directory")
		}
	}
	if t.PanelURL != "" {
		u, err := url.Parse(t.PanelURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("telegram.panel_url must be an HTTPS URL without credentials, query or fragment")
		}
	}
	c.PersonalChat = true
	c.SpeechCommand, c.StickerDir, c.ActivityCommand, c.PanelURL = t.SpeechCommand, t.StickerDir, t.ActivityCommand, t.PanelURL
	return nil
}
