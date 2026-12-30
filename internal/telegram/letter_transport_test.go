package telegram

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func letterClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.Method != http.MethodPost {
			t.Error("expected POST")
		}
		handler(w, r)
	}))
	t.Cleanup(func() {
		server.Close()
		if got := count.Load(); got != 1 {
			t.Errorf("got %d requests, want one", got)
		}
	})
	client := New("offline-token", nil)
	client.baseURL = server.URL
	return client
}

func TestLetterBodies(t *testing.T) {
	dir := t.TempDir()
	var photos []AlbumPart
	var payloads [][]byte
	for i := range 2 {
		var data bytes.Buffer
		if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 20+i, 20))); err != nil {
			t.Fatal(err)
		}
		name := strconv.Itoa(i) + ".png"
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		photos = append(photos, AlbumPart{Kind: "photo", Name: name, Path: path})
		payloads = append(payloads, data.Bytes())
	}
	for _, tc := range []struct {
		name   string
		edit   bool
		photos []AlbumPart
	}{
		{"send", false, nil}, {"edit", true, nil},
		{"send_photos", false, photos}, {"edit_photos", true, photos},
	} {
		t.Run(tc.name, func(t *testing.T) {
			html := "<p>Before &amp; after</p>"
			if tc.photos != nil {
				html += `<img src="tg://photo?id=p0"><p>Middle</p><img src="tg://photo?id=p1">`
			}
			client := letterClient(t, func(w http.ResponseWriter, r *http.Request) {
				method := "sendRichMessage"
				want := map[string]any{"chat_id": float64(7), "message_thread_id": float64(12), "message_effect_id": "555"}
				if tc.edit {
					method = "editMessageText"
					want = map[string]any{"chat_id": float64(7), "message_id": float64(41)}
				}
				if filepath.Base(r.URL.Path) != method {
					t.Error("unexpected method")
				}
				rich := map[string]any{"html": html}
				var got map[string]any
				if tc.photos == nil {
					if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&got) != nil {
						t.Error("expected JSON body")
					}
				} else {
					if err := r.ParseMultipartForm(1 << 20); err != nil {
						t.Error(err)
						return
					}
					if len(r.MultipartForm.File) != 2 || len(r.MultipartForm.Value) != len(want)+1 {
						t.Error("unexpected form fields")
					}
					got = map[string]any{}
					for key, value := range want {
						if num, ok := value.(float64); ok {
							want[key] = strconv.Itoa(int(num))
						}
						got[key] = r.FormValue(key)
					}
					var body map[string]any
					if err := json.Unmarshal([]byte(r.FormValue("rich_message")), &body); err != nil {
						t.Error(err)
					}
					got["rich_message"] = body
					var media []any
					for i, payload := range payloads {
						id := "p" + strconv.Itoa(i)
						media = append(media, map[string]any{"id": id, "media": map[string]any{"type": "photo", "media": "attach://" + id}})
						file, header, err := r.FormFile(id)
						if err != nil {
							t.Error(err)
							return
						}
						data, err := io.ReadAll(file)
						file.Close()
						if err != nil || !bytes.Equal(data, payload) || header.Filename != photos[i].Name {
							t.Error("photo order or data changed")
						}
					}
					rich["media"] = media
				}
				want["rich_message"] = rich
				if !reflect.DeepEqual(got, want) {
					t.Errorf("got %#v, want %#v", got, want)
				}
				io.WriteString(w, `{"ok":true,"result":{"chat":{"id":7},"message_thread_id":12,"message_id":41}}`)
			})
			if tc.edit {
				if _, err := client.EditLetter(t.Context(), 7, 41, html, tc.photos); err != nil {
					t.Fatal(err)
				}
			} else if sent, err := client.SendLetter(t.Context(), 7, 12, html, "555", tc.photos); err != nil || sent.MessageID != 41 {
				t.Fatalf("send: %v, %v", sent, err)
			}
		})
	}
}

func TestLetterNoFallback(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		uncertain      bool
	}{
		{"transport", "", true},
		{"permission", `{"ok":false,"error_code":403,"description":"offline-token private-letter"}`, false},
		{"markup", `{"ok":false,"error_code":400,"description":"Bad Request: can't parse rich private-letter"}`, false},
		{"wrong_topic", `{"ok":true,"result":{"chat":{"id":7},"message_id":41,"message_thread_id":11}}`, true},
		{"trailing_data", `{"ok":true,"result":{"chat":{"id":7},"message_id":41,"message_thread_id":12}}private-letter`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := letterClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.response == "" {
					panic(http.ErrAbortHandler)
				}
				io.WriteString(w, tc.response)
			})
			sent, err := client.SendLetter(t.Context(), 7, 12, "<p>private-letter</p>", "123", nil)
			if err == nil || DeliveryUncertain(err) != tc.uncertain || sent.MessageID != 0 || strings.Contains(err.Error(), "offline-token") || strings.Contains(err.Error(), "private-letter") {
				t.Fatalf("unexpected failure: %v, %v", sent, err)
			}
		})
	}
	t.Run("unchanged", func(t *testing.T) {
		client := letterClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: message is not modified"}`)
		})
		if _, err := client.EditLetter(t.Context(), 7, 41, "<p>unchanged</p>", nil); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCustomEmojiLookup(t *testing.T) {
	ids := []string{"123", "9007199254740993"}
	const first = `{"custom_emoji_id":"123","emoji":"\u2764"}`
	const second = `{"custom_emoji_id":"9007199254740993","emoji":"\u2600"}`
	want := map[string]string{"123": "\u2764", "9007199254740993": "\u2600"}
	for _, tc := range []struct {
		name   string
		ids    []string
		result string
		ok     bool
	}{
		{"menu", nil, first + "," + second + ",{}", true},
		{"reordered", ids, second + "," + first, true},
		{"wrong_id", ids, first + `,{"custom_emoji_id":"9007199254740992","emoji":"\u2600"}`, false},
		{"duplicate", ids, first + "," + first, false},
		{"missing", ids, first, false},
		{"empty_alt", ids, first + `,{"custom_emoji_id":"9007199254740993"}`, false},
		{"unavailable", ids, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := letterClient(t, func(w http.ResponseWriter, r *http.Request) {
				var fields map[string][]string
				method := "getForumTopicIconStickers"
				params := map[string][]string{}
				if tc.ids != nil {
					method = "getCustomEmojiStickers"
					params["custom_emoji_ids"] = tc.ids
				}
				if filepath.Base(r.URL.Path) != method || json.NewDecoder(r.Body).Decode(&fields) != nil || !reflect.DeepEqual(fields, params) {
					t.Error("unexpected emoji query")
				}
				if tc.result == "" {
					w.WriteHeader(http.StatusServiceUnavailable)
					io.WriteString(w, `{"ok":false,"error_code":503,"description":"offline-token"}`)
					return
				}
				io.WriteString(w, `{"ok":true,"result":[`+tc.result+`]}`)
			})
			got, err := client.CustomEmoji(t.Context(), tc.ids)
			if tc.ok && (err != nil || !reflect.DeepEqual(got, want)) || !tc.ok && (err == nil || got != nil || strings.Contains(err.Error(), "offline-token")) {
				t.Fatalf("unexpected emoji result: %v, %v", got, err)
			}
		})
	}
}
