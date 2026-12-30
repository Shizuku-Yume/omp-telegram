package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestSchedulerLetterEncoding(t *testing.T) {
	var out bytes.Buffer
	err := renderLetter(strings.NewReader(`{"effect":"party","blocks":[{"kind":"details","title":"after","text":"**yes**"},{"kind":"photo","path":"not-a-real-file.jpg"},{"kind":"photo","path":"another.png"}]}`), &out)
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Effect string `json:"message_effect_id"`
		Rich   struct {
			HTML  string `json:"html"`
			Media []struct {
				ID    string
				Media map[string]string
			} `json:"media"`
		} `json:"rich_message"`
	}
	if err := json.Unmarshal(out.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), ".jpg") || !strings.Contains(data.Rich.HTML, "<summary>after</summary>") || !strings.Contains(data.Rich.HTML, "tg://photo?id=p1") || data.Effect != "5046509860389126442" || len(data.Rich.Media) != 2 || data.Rich.Media[1].Media["media"] != "attach://p1" {
		t.Fatal(out.String())
	}
	for _, raw := range []string{`{"blocks":[{"kind":"text","text":"x"}],"chat_id":1}`, `{"effect":"invalid","blocks":[{"kind":"text","text":"x"}]}`, `{"blocks":[{"kind":"text","text":"x"}]} {}`} {
		out.Reset()
		if renderLetter(strings.NewReader(raw), &out) == nil || out.Len() > 0 {
			t.Errorf("unsafe request produced output %s", raw)
		}
	}
}
