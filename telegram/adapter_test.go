package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CoreMatch/Vicar/bridge"
)

func TestAdmission(t *testing.T) {
	a := Adapter{self: user{ID: 7, Username: "VicarBot"}}
	for _, tc := range []struct {
		body, text, ref string
		mention, ok     bool
	}{
		{`"text":"/mc@VicarBot status"`, "/mc status", "", false, true},
		{`"text":"/mc@otherbot status"`, "", "", false, false},
		{`"text":"@vicarbot why?", "reply_to_message":{"message_id":15,"from":{"id":7}}`, "why?", "15", true, true},
		{`"text":"@VicarBot"`, "", "", true, true},
		{`"caption":"/mc status"`, "", "", false, false},
		{`"text":"/mc status","sender_chat":{"id":-1}`, "", "", false, false},
		{`"text":"/mc status","forward_origin":{}`, "", "", false, false},
	} {
		var u update
		if err := json.Unmarshal([]byte(`{"message":{"chat":{"type":"supergroup","id":-3},"from":{"id":5},"message_id":10,`+tc.body+`}}`), &u); err != nil {
			t.Fatal(err)
		}
		e, ok := a.event(u)
		if ok != tc.ok || ok && (e.Content != tc.text || e.Reference != tc.ref || e.Mentioned != tc.mention || e.Sender != "5" || e.Group != "-3") {
			t.Fatalf("%s: %+v %v", tc.body, e, ok)
		}
		u.Message.Chat.Type = "private"
		if _, ok := a.event(u); ok {
			t.Fatal("private chat admitted")
		}
		u.Message.Chat.Type = "group"
		u.Message.From.Bot = true
		if _, ok := a.event(u); ok {
			t.Fatal("bot admitted")
		}
	}
}

func TestPollingAndCallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var events []bridge.Event
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var fields map[string]any
		json.NewDecoder(r.Body).Decode(&fields)
		switch r.URL.Path {
		case "/answerCallbackQuery":
			if fields["callback_query_id"] != "20" {
				t.Error(fields)
			}
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		case "/getUpdates":
			if fields["offset"] == nil {
				fmt.Fprint(w, `{"ok":true,"result":[{"update_id":18,"callback_query":{"id":"20","data":"vicar:skin","from":{"id":42},"message":{"message_id":6,"chat":{"type":"group","id":-3},"from":{"id":7,"is_bot":true}}}}]}`)
			} else {
				if fields["offset"] != float64(19) {
					t.Error(fields)
				}
				cancel()
			}
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer server.Close()
	a := Adapter{client: server.Client(), endpoint: server.URL + "/", self: user{ID: 7}}
	if err := a.Run(ctx, func(e bridge.Event) { events = append(events, e) }); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != context.Canceled || a.Ready() || len(events) != 1 || events[0].Sender != "42" || events[0].ID != "6:20" || events[0].Content != "/vicar skin" {
		t.Fatal(events, ctx.Err())
	}
}

func TestDelivery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sendAnimation" {
			if r.FormValue("caption") != "caption" || r.FormValue("reply_parameters") != `{"message_id":6}` {
				t.Error("GIF metadata")
			}
			file, _, err := r.FormFile("animation")
			if err != nil {
				t.Error(err)
			} else {
				file.Close()
			}
		} else {
			var body struct {
				Text   string
				Markup json.RawMessage `json:"reply_markup"`
				Reply  struct {
					ID int `json:"message_id"`
				} `json:"reply_parameters"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			switch body.Text {
			case "limited":
				w.WriteHeader(429)
				fmt.Fprint(w, `{"ok":false,"error_code":429,"parameters":{"retry_after":8}}`)
				return
			case "lost":
				return
			case "denied":
				w.WriteHeader(403)
				fmt.Fprint(w, `{"ok":false,"error_code":403}`)
				return
			case "answer":
				if body.Reply.ID != 6 {
					t.Error(body)
				}
			default:
				if !strings.Contains(string(body.Markup), "vicar:bind") || strings.Contains(string(body.Markup), "shout") || !strings.Contains(body.Text, "/vicar shout") {
					t.Error(body)
				}
			}
		}
		fmt.Fprint(w, `{"ok":true,"result":{"message_id":13}}`)
	}))
	defer server.Close()
	a := Adapter{client: server.Client(), endpoint: server.URL + "/"}
	ctx := t.Context()
	d, id := a.SendReferencedReply(ctx, bridge.Event{Group: "-3", ID: "6"}, "answer")
	if d.Status != "delivered" || id != "13" {
		t.Fatal(d, id)
	}
	if d := a.SendGIF(ctx, "-3", []byte("GIF"), "6:20", "caption"); d.Status != "delivered" {
		t.Fatal(d)
	}
	panel := bridge.Panel{Rows: [][]bridge.Button{{{ID: "bind", Enter: true}, {ID: "shout", Command: "shout "}}}}
	if d := a.SendPanel(ctx, "-3", panel, "6"); d.Status != "delivered" {
		t.Fatal(d)
	}
	for text, want := range map[string]string{"limited": "retry", "denied": "failed", "lost": "unknown"} {
		if d := a.Send(ctx, "-3", text, ""); d.Status != want || text == "limited" && d.RetryAfter != 8*time.Second {
			t.Fatal(d)
		}
	}
}
