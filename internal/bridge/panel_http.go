package bridge

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const panelLifetime = 30 * time.Minute

type panelCall struct {
	Action     string `json:"action"`
	Value      string `json:"value"`
	Thread     int64  `json:"thread"`
	Generation int64  `json:"generation"`
	RequestID  string `json:"requestId"`
	ctx        context.Context
	reply      chan panelReply
	resumeFile string
}

type panelReply struct {
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"`
}

func (p *panelCall) respond(v panelReply) {
	select {
	case p.reply <- v:
	default:
	}
}
func (p *panelCall) ok(data any)     { p.respond(panelReply{Data: data}) }
func (p *panelCall) fail(msg string) { p.respond(panelReply{Error: msg}) }

func (b *Bridge) panelEnabled() bool { return b.cfg.PersonalChat && b.cfg.PanelURL != "" }

// Telegram signs the decoded fields, including any newer fields we don't consume.
func (b *Bridge) authorizePanel(auth string, now time.Time) bool {
	raw, ok := strings.CutPrefix(auth, "tma ")
	if !ok || !b.panelEnabled() || len(raw) > 8192 {
		return false
	}
	fields, err := url.ParseQuery(raw)
	if err != nil {
		return false
	}
	sig, err := hex.DecodeString(fields.Get("hash"))
	if err != nil || len(sig) != sha256.Size {
		return false
	}
	keys := make([]string, 0, len(fields))
	for k, v := range fields {
		if len(v) != 1 || k == "" || strings.ContainsAny(k, "=\n\r") || strings.ContainsAny(v[0], "\n\r") {
			return false
		}
		if k != "hash" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	secret := hmac.New(sha256.New, []byte("WebAppData"))
	secret.Write([]byte(b.cfg.Token))
	mac := hmac.New(sha256.New, secret.Sum(nil))
	for i, k := range keys {
		if i != 0 {
			mac.Write([]byte{'\n'})
		}
		io.WriteString(mac, k+"="+fields.Get(k))
	}
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return false
	}
	timestamp, err := strconv.ParseInt(fields.Get("auth_date"), 10, 64)
	if err != nil || timestamp < now.Add(-panelLifetime).Unix() || timestamp > now.Add(30*time.Second).Unix() {
		return false
	}
	var user struct {
		ID int64 `json:"id"`
	}
	return json.Unmarshal([]byte(fields.Get("user")), &user) == nil && b.personalChat(user.ID, 0)
}

// Mutations are never automatically replayed. Reject double submissions even
// while the first HTTP response is outstanding, without retaining its body.
type panelAPI struct {
	b      *Bridge
	origin string
	mu     sync.Mutex
	seen   map[string]time.Time
	slots  chan struct{}
}

func (s *panelAPI) claim(id string, now time.Time) bool {
	if len(id) < 8 || len(id) > 80 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, end := range s.seen {
		if !now.Before(end) {
			delete(s.seen, k)
		}
	}
	if _, ok := s.seen[id]; ok || len(s.seen) >= 4096 {
		return false
	}
	s.seen[id] = now.Add(panelLifetime)
	return true
}

func (s *panelAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	write := func(code int, reply panelReply) { w.WriteHeader(code); _ = json.NewEncoder(w).Encode(reply) }
	reject := func(code int, msg string) { write(code, panelReply{Error: msg}) }
	if r.URL.Path != "/api" || r.URL.RawQuery != "" || r.Method != http.MethodPost {
		reject(404, "请求无效")
		return
	}
	now := time.Now()
	if r.Header.Get("Origin") != s.origin || !s.b.authorizePanel(r.Header.Get("Authorization"), now) {
		reject(401, "请从 Telegram 私聊重新打开面板。")
		return
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		reject(429, "请稍后再试。")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	p := &panelCall{Generation: -1, ctx: ctx, reply: make(chan panelReply, 1)}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(p) != nil || dec.Decode(new(any)) != io.EOF || p.Thread < 0 || !p.valid() {
		reject(400, "操作无效，请刷新面板。")
		return
	}
	if !s.b.maintenance.TryRLock() {
		reject(503, "服务维护中，请稍后刷新。")
		return
	}
	defer s.b.maintenance.RUnlock()
	if p.mutation() && !s.claim(p.RequestID, now) {
		reject(409, "请勿重复提交，刷新后查看结果。")
		return
	}
	switch p.Action {
	case "activity", "reminders":
		s.b.panelActivity(p)
	case "studio_list", "studio_detail", "studio_chunk", "studio_submit", "calendar_summary", "calendar_list", "recent_activity", "calendar_save", "calendar_later", "calendar_done", "calendar_cancel", "memory_list", "memory_detail", "memory_correct":
		s.b.panelCompanion(p)
	case "display":
		s.mu.Lock()
		display, err := s.b.savePanelDisplay(p.Value)
		s.mu.Unlock()
		if err != nil {
			p.fail("未能保存显示设置。")
		} else {
			p.ok(display)
		}
	default:
		select {
		case s.b.panelCalls <- p:
		case <-ctx.Done():
		case <-s.b.ctx.Done():
		}
	}
	select {
	case reply := <-p.reply:
		if p.Action == "dashboard" && reply.Error == "" {
			s.b.dashboardExtras(ctx, reply.Data.(map[string]any))
		}
		if reply.Error != "" {
			write(409, reply)
		} else {
			write(200, reply)
		}
	case <-ctx.Done():
		reject(504, "尚未确认结果，请刷新查看，不要重复提交。")
	case <-s.b.ctx.Done():
		reject(503, "服务正在重启，请稍后刷新。")
	}
}

func (p *panelCall) valid() bool {
	switch p.Action {
	case "home", "dashboard", "models", "sessions", "queue", "new", "stop", "activity", "model_result", "context", "compact", "handoff", "inherit", "calendar_summary", "recent_activity":
		return p.Value == ""
	case "status":
		return p.Value == "" || p.Value == "detail"
	case "widget":
		return p.Value == "" || p.Value == "test" || p.Value == "off"
	case "studio_detail", "studio_chunk", "studio_submit":
		return p.Thread == 0 && p.Value != "" && len(p.Value) <= 12<<10
	case "studio_list":
		return p.Thread == 0
	case "timeline", "artifacts", "ask", "calendar_list", "memory_list":
		return true
	case "reminders":
		return p.Value == "" || activityAction.MatchString(p.Value)
	case "thinking", "model", "resume", "display", "followup", "model_favorite", "model_once", "model_cancel", "sessionRename", "sessionFavorite", "queueEdit", "queueCancel", "queueMove", "askSubmit", "askCancel", "artifactResend", "calendar_save", "calendar_later", "calendar_done", "calendar_cancel", "memory_detail", "memory_correct", "recoverOld":
		return strings.TrimSpace(p.Value) != ""
	default:
		return false
	}
}

func (p *panelCall) mutation() bool {
	switch p.Action {
	case "studio_submit":
		return true
	case "widget":
		return p.Value != ""
	case "new", "resume", "stop", "model", "thinking", "followup", "display", "model_favorite", "model_once", "model_cancel", "sessionRename", "sessionFavorite", "queueEdit", "queueCancel", "queueMove", "compact", "handoff", "inherit", "askSubmit", "askCancel", "artifactResend", "calendar_save", "calendar_later", "calendar_done", "calendar_cancel", "memory_correct", "recoverOld":
		return true
	case "reminders":
		return p.Value != "" && !strings.HasPrefix(p.Value, "pa:list:")
	default:
		return false
	}
}

func (b *Bridge) startPanel() error {
	if err := b.loadPanelDisplay(); err != nil {
		return err
	}
	u, err := url.Parse(b.cfg.PanelURL)
	if err != nil {
		return errors.New("invalid panel URL")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:18936")
	if err != nil {
		return err
	}
	b.panelCalls = make(chan *panelCall, 8)
	api := &panelAPI{b: b, origin: u.Scheme + "://" + u.Host, seen: make(map[string]time.Time), slots: make(chan struct{}, 8)}
	server := &http.Server{Handler: api, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384, ErrorLog: log.New(io.Discard, "", 0), BaseContext: func(net.Listener) context.Context { return b.ctx }}
	b.wg.Add(2)
	go func() {
		defer b.wg.Done()
		if err := server.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			b.fail(err)
		}
	}()
	go func() {
		defer b.wg.Done()
		<-b.ctx.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if server.Shutdown(ctx) != nil {
			_ = server.Close()
		}
	}()
	return nil
}
