package bridge

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"omp-telegram/internal/store"
)

func savedQuality(t *testing.T, b *Bridge) qualityDay {
	t.Helper()
	var raw string
	requireStoreOK(t, b.db.DB.QueryRow("SELECT summary FROM quality_daily ORDER BY day DESC LIMIT 1").Scan(&raw))
	if strings.Contains(raw, "sensitive") || strings.Contains(raw, "12345678987654") {
		t.Fatal("private event information escaped into daily counters")
	}
	var d qualityDay
	requireStoreOK(t, json.Unmarshal([]byte(raw), &d))
	return d
}

func TestQualityAssistantReconciliation(t *testing.T) {
	w := personalTask(t)
	w.b.startQualityWithClock(func() time.Time { return time.Date(2026, 1, 1, 8, 0, 0, 0, time.UTC) })
	w.qualityTurn.received = time.Now().Add(-time.Second)
	w.event([]byte(`{"type":"agent_start"}`))
	w.event([]byte(`{"type":"turn_start"}`))
	w.event([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"thinking_delta","delta":"sensitive"}}`))
	if w.qualityTurn.first {
		t.Fatal("thinking was reported as visible text")
	}
	w.event([]byte(`{"type":"tool_execution_end","toolName":"sensitive","toolCallId":"12345678987654","isError":true}`))
	w.event([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"sensitive"}}`))
	w.event([]byte(`{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":" again"}}`))
	const m = `{"role":"assistant","provider":"actual","model":"vendor/model-a","duration":500,"usage":{"output":30},"stopReason":"stop","content":[{"type":"text","text":"sensitive again"}]}`
	w.event([]byte(`{"type":"message_end","message":` + m + `}`))
	w.event([]byte(`{"type":"agent_end","messages":[` + m + `]}`))
	w.b.stopQuality()
	d := savedQuality(t, w.b)
	if d.Metrics["wait"].Count != 1 || d.Metrics["first"].Count != 1 || d.Metrics["tool"].Failed != 1 {
		t.Fatalf("unexpected timing or tool samples: %+v", d.Metrics)
	}
	model := d.Models["actual|vendor/model-a"]
	if model == nil || model.Count != 1 || model.Tokens != 30 || model.Millis != 500 {
		t.Fatalf("duplicate or misattributed assistant call: %+v", model)
	}
}

func TestQualityRetentionAndRecovery(t *testing.T) {
	w := personalTask(t)
	b := w.b
	requireStoreOK(t, b.db.InitQuality())
	// Either side of midnight UTC is one reporting day in Beijing.
	requireStoreOK(t, b.db.SaveQualityDay("2025-12-18", []byte(`{}`)))
	b.startQualityWithClock(func() time.Time { return time.Date(2025, 12, 31, 23, 0, 0, 0, time.UTC) })
	b.qualityReceived(12345678987654)
	b.qualityReceived(12345678987654 + 1024)
	if !b.qualityReceipt(12345678987654).IsZero() {
		t.Fatal("overwritten receipt attributed to an unrelated input")
	}
	b.qualitySpeech(w.key, "asr", 100*time.Millisecond, errors.New("sensitive"))
	b.qualitySpeech(target{chat: -1}, "tts", time.Second, nil)
	b.qualityDelivery(w.key, store.OutboxUncertain)
	w.timelineCompactEvent("auto_compaction_start", nil)
	w.timelineCompactEvent("auto_compaction_end", []byte(`{"errorMessage":"sensitive"}`))
	b.stopQuality()
	b.startQualityWithClock(func() time.Time { return time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC) })
	b.qualitySpeech(w.key, "asr", time.Hour, nil)
	b.qualityDelivery(w.key, store.OutboxFailed)
	w.qualityAssistant(message{Role: "assistant", Provider: "actual", ModelID: "sensitive private label", ErrorMessage: "sensitive", StopReason: "error"}, false)
	b.stopQuality()
	var n int
	requireStoreOK(t, b.db.DB.QueryRow("SELECT count(*) FROM quality_daily WHERE day!='2026-01-01'").Scan(&n))
	if n != 0 {
		t.Fatal("expired daily report retained")
	}
	d := savedQuality(t, b)
	if m := d.Models["unknown|unknown"]; m == nil || m.Failed != 1 || m.Millis != 0 {
		t.Fatalf("invalid model identity or missing speed treated as valid: %+v", m)
	}
	if a := d.Metrics["asr"]; a == nil || a.Count != 2 || a.Failed != 1 || a.Buckets[1] != 1 || a.Buckets[len(a.Buckets)-1] != 1 || d.Metrics["tts"] != nil {
		t.Fatalf("scope, restart or histogram error: %+v", a)
	}
	if m := d.Metrics["delivery"]; m == nil || m.Uncertain != 1 || m.Failed != 1 || m.Count != 2 {
		t.Fatalf("uncertain and rejected deliveries conflated: %+v", m)
	}
	if m := d.Metrics["autoCompact"]; m == nil || m.Count != 1 || m.Failed != 1 {
		t.Fatalf("panel-independent compaction not recorded: %+v", m)
	}
}
