// Package telegram connects Vicar to Telegram groups via the Bot API.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/CoreMatch/Vicar-Armorial/bot"
	"github.com/CoreMatch/Vicar/bridge"
	"github.com/CoreMatch/Vicar/bridgeapi"
)

type Adapter struct {
	endpoint string
	client   *http.Client
	self     user
	ready    atomic.Bool
}
type user struct {
	ID        int64
	Username  string
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Bot       bool   `json:"is_bot"`
}
type message struct {
	ID   int64 `json:"message_id"`
	Chat struct {
		ID   int64
		Type string
	}
	From       user
	SenderChat json.RawMessage `json:"sender_chat"`
	Forward    json.RawMessage `json:"forward_origin"`
	Text       string
	Reply      *message `json:"reply_to_message"`
}
type update struct {
	ID       int64 `json:"update_id"`
	Message  *message
	Callback *struct {
		ID, Data string
		From     user
		Message  *message
	} `json:"callback_query"`
}

func number(n int64) string { return strconv.FormatInt(n, 10) }
func New(ctx context.Context, token string) (*Adapter, error) {
	if strings.ContainsAny(token, "/?#%") {
		return nil, errors.New("invalid Telegram token")
	}
	a := &Adapter{endpoint: "https://api.telegram.org/bot" + token + "/", client: bridgeapi.Client(35 * time.Second)}
	if a.call(ctx, "getMe", nil, nil, &a.self).Status != "delivered" || !a.self.Bot || a.self.ID <= 0 || a.self.Username == "" {
		return nil, errors.New("Telegram getMe failed")
	}
	return a, nil
}
func (*Adapter) Name() string       { return "telegram" }
func (a *Adapter) Instance() string { return "telegram:" + number(a.self.ID) }
func (a *Adapter) Ready() bool      { return a.ready.Load() }

func (a *Adapter) event(u update) (bridge.Event, bool) {
	var e bridge.Event
	m := u.Message
	if q := u.Callback; q != nil {
		m = q.Message
		if m == nil || m.From.ID != a.self.ID || q.ID == "" || q.From.ID <= 0 || q.From.Bot {
			return e, false
		}
		e.Content = bot.Action(q.Data)
		if e.Content == "" {
			return e, false
		}
		e.Sender = number(q.From.ID)
		e.ID = number(m.ID) + ":" + q.ID
	} else {
		if m == nil || m.From.ID <= 0 || m.From.Bot || len(m.SenderChat) > 0 || len(m.Forward) > 0 || m.Text == "" {
			return e, false
		}
		e.ID = number(m.ID)
		e.Sender = number(m.From.ID)
		e.SenderName = strings.TrimSpace(m.From.FirstName + " " + m.From.LastName)
		if e.SenderName == "" {
			e.SenderName = m.From.Username
		}
		text := strings.TrimLeft(m.Text, " \t")
		end := strings.IndexAny(text, " \t")
		if end < 0 {
			end = len(text)
		}
		word := text[:end]
		if strings.EqualFold(word, "@"+a.self.Username) {
			e.Mentioned = true
			text = strings.TrimLeft(text[end:], " \t")
		} else if strings.HasPrefix(word, "/") {
			if cmd, target, ok := strings.Cut(word, "@"); ok {
				if !strings.EqualFold(target, a.self.Username) {
					return e, false
				}
				text = cmd + text[end:]
			}
		}
		e.Content = text
		if m.Reply != nil {
			e.Quoted = true
			if m.Reply.From.ID == a.self.ID {
				e.Reference = number(m.Reply.ID)
			}
		}
	}
	if m.ID <= 0 || m.Chat.ID >= 0 || (m.Chat.Type != "group" && m.Chat.Type != "supergroup") {
		return e, false
	}
	e.Group = number(m.Chat.ID)
	e.Plain = !e.Quoted
	return e, true
}

func (a *Adapter) Run(ctx context.Context, admit func(bridge.Event)) error {
	defer a.ready.Store(false)
	args := map[string]any{"allowed_updates": []string{"message", "callback_query"}, "timeout": 0, "limit": 25}
	for ctx.Err() == nil {
		var batch []update
		d := a.call(ctx, "getUpdates", args, nil, &batch)
		if d.Status != "delivered" {
			a.ready.Store(false)
			if d.Status == "failed" {
				return errors.New("Telegram polling rejected, check bot token and webhook configuration")
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(max(3*time.Second, d.RetryAfter)):
			}
			continue
		}
		a.ready.Store(true)
		args["timeout"] = 25
		for _, u := range batch {
			if event, ok := a.event(u); ok {
				if u.Callback != nil {
					a.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": u.Callback.ID}, nil, nil)
				}
				admit(event)
			}
			args["offset"] = u.ID + 1
		}
	}
	return nil
}

func (a *Adapter) call(ctx context.Context, method string, fields map[string]any, gif []byte, out any) bridge.Delivery {
	if method != "getUpdates" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
	}
	unknown := bridge.Delivery{Status: "unknown", Code: "delivery_unknown"}
	if fields == nil {
		fields = map[string]any{}
	}
	var buf bytes.Buffer
	mime := "application/json"
	if gif == nil {
		if err := json.NewEncoder(&buf).Encode(fields); err != nil {
			return unknown
		}
	} else {
		w := multipart.NewWriter(&buf)
		mime = w.FormDataContentType()
		for key, value := range fields {
			text, ok := value.(string)
			if !ok {
				raw, err := json.Marshal(value)
				if err != nil {
					return unknown
				}
				text = string(raw)
			}
			if w.WriteField(key, text) != nil {
				return unknown
			}
		}
		file, err := w.CreateFormFile("animation", "skin.gif")
		if err != nil {
			return unknown
		}
		if _, err = file.Write(gif); err != nil || w.Close() != nil {
			return unknown
		}
	}
	req, err := http.NewRequestWithContext(ctx, "POST", a.endpoint+method, &buf)
	if err != nil {
		return unknown
	}
	req.Header.Set("Content-Type", mime)
	res, err := a.client.Do(req)
	// Transport errors may contain the credential-bearing request URL.
	if err != nil {
		return unknown
	}
	defer res.Body.Close()
	var r struct {
		OK         bool
		Result     json.RawMessage
		Code       int `json:"error_code"`
		Parameters struct {
			Retry int `json:"retry_after"`
		}
	}
	if json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&r) != nil {
		return unknown
	}
	switch {
	case res.StatusCode == 200 && r.OK:
		if out != nil && (string(r.Result) == "null" || json.Unmarshal(r.Result, out) != nil) {
			return unknown
		}
		return bridge.Delivery{Status: "delivered"}
	case r.Code == 429:
		return bridge.Delivery{Status: "retry", Code: "delivery_rate_limited", RetryAfter: time.Duration(min(max(r.Parameters.Retry, 1), 86400)) * time.Second}
	case r.Code == 401 || r.Code == 403:
		return bridge.Delivery{Status: "failed", Code: "delivery_denied"}
	case r.Code >= 400 && r.Code < 500 && r.Code != 408:
		return bridge.Delivery{Status: "failed", Code: "delivery_rejected"}
	}
	return unknown
}

func (a *Adapter) send(ctx context.Context, group, text, reply string, keyboard any, gif []byte) (bridge.Delivery, string) {
	fields := map[string]any{"chat_id": group}
	if reply != "" {
		original, _, _ := strings.Cut(reply, ":")
		id, err := strconv.ParseInt(original, 10, 64)
		if err != nil || id <= 0 {
			return bridge.Delivery{Status: "failed", Code: "delivery_rejected"}, ""
		}
		fields["reply_parameters"] = map[string]any{"message_id": id}
	}
	method := "sendMessage"
	if gif != nil {
		method = "sendAnimation"
		fields["caption"] = text
	} else {
		fields["text"] = text
		fields["link_preview_options"] = map[string]bool{"is_disabled": true}
		if keyboard != nil {
			fields["reply_markup"] = map[string]any{"inline_keyboard": keyboard}
		}
	}
	var result message
	d := a.call(ctx, method, fields, gif, &result)
	if result.ID <= 0 {
		if d.Status == "delivered" {
			d = bridge.Delivery{Status: "unknown", Code: "delivery_unknown"}
		}
		return d, ""
	}
	return d, number(result.ID)
}

func (a *Adapter) Send(ctx context.Context, group, text, reply string) bridge.Delivery {
	d, _ := a.send(ctx, group, text, reply, nil, nil)
	return d
}
func (a *Adapter) SendReferencedReply(ctx context.Context, e bridge.Event, text string) (bridge.Delivery, string) {
	return a.send(ctx, e.Group, text, e.ID, nil, nil)
}
func (a *Adapter) SendGIF(ctx context.Context, group string, gif []byte, reply, caption string) bridge.Delivery {
	d, _ := a.send(ctx, group, caption, reply, nil, gif)
	return d
}
func (a *Adapter) SendPanel(ctx context.Context, group string, p bridge.Panel, reply string) bridge.Delivery {
	text, rows := bot.Menu(p)
	var keyboard [][]map[string]string
	for _, row := range rows {
		var buttons []map[string]string
		for _, b := range row {
			item := map[string]string{"text": b.Label}
			if b.URL != "" {
				item["url"] = b.URL
			} else {
				item["callback_data"] = "vicar:" + b.ID
			}
			buttons = append(buttons, item)
		}
		keyboard = append(keyboard, buttons)
	}
	text = strings.NewReplacer("**", "", "\\", "").Replace(text)
	d, _ := a.send(ctx, group, text, reply, keyboard, nil)
	return d
}
