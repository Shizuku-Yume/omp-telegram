package config

import "testing"

func TestRestrictPersonalChat(t *testing.T) {
	raw := telegramFileConfig{PersonalChat: true, PanelURL: "https://example.org/panel/"}
	c := Config{AllowedUsers: []int64{42}, AllowedChats: []int64{42, 43}}
	if c.personalSettings(raw) == nil {
		t.Fatal("multiple destinations accepted")
	}
	c.AllowedChats = []int64{43}
	if c.personalSettings(raw) == nil {
		t.Fatal("user and chat mismatch")
	}
	c.AllowedChats = []int64{42}
	if err := c.personalSettings(raw); err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{"http://example.org", "https://x:y@example.org/", "https://example.org/?token=private"} {
		raw.PanelURL = url
		if c.personalSettings(raw) == nil {
			t.Errorf("accepted unsafe panel URL %q", url)
		}
	}
	raw.PanelURL = ""
	raw.SpeechCommand = "./run"
	if c.personalSettings(raw) == nil {
		t.Fatal("relative executable accepted")
	}
}
