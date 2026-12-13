package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGroupCommandThroughBridge(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	config, err := os.ReadFile("../../config/vicar.example.json")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "bridge.json")
	body := strings.NewReplacer("2805", strconv.Itoa(port), "vicar-telegram.sqlite", filepath.Join(dir, "bridge.sqlite")).Replace(string(config))
	if err := os.WriteFile(file, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	for i, key := range []string{"TELEGRAM_BOT_TOKEN", "VICAR_PROFILE_CLIENT_ID", "VICAR_PROFILE_CLIENT_SECRET", "TELEGRAM_MC_COMMAND_TOKEN", "TELEGRAM_MC_PRODUCER_TOKEN", "TELEGRAM_HA_COMMAND_TOKEN", "TELEGRAM_HA_PRODUCER_TOKEN"} {
		t.Setenv(key, strings.Repeat(string(rune('a'+i)), 32))
	}
	t.Setenv("TELEGRAM_CHAT_ID", "-3")
	t.Setenv("VICAR_PORTAL_REDIS_URL", "redis://127.0.0.1:1/0")
	t.Setenv("VICAR_PORTAL_SUMMARY_TOKEN", strings.Repeat("s", 32))
	t.Setenv("VICAR_EXTRA_CA_CERTS", "")
	t.Setenv("NODE_EXTRA_CA_CERTS", "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var polls, commands, sends atomic.Int32
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	http.DefaultTransport = roundTrip(func(r *http.Request) (*http.Response, error) {
		var result string
		switch filepath.Base(r.URL.Path) {
		case "getMe":
			result = `{"ok":true,"result":{"id":7,"is_bot":true,"username":"VicarBot"}}`
		case "getUpdates":
			if polls.Add(1) > 1 {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			result = `{"ok":true,"result":[
 {"update_id":1,"message":{"message_id":10,"chat":{"id":-2,"type":"group"},"from":{"id":5},"text":"/mc status"}},
 {"update_id":2,"message":{"message_id":11,"chat":{"id":-3,"type":"group"},"from":{"id":5},"text":"/mc@VicarBot status"}},
 {"update_id":3,"message":{"message_id":11,"chat":{"id":-3,"type":"group"},"from":{"id":5},"text":"/mc@VicarBot status"}}]}`
		case "commands":
			commands.Add(1)
			if r.URL.Port() != "2803" || r.Header.Get("Authorization") != "Bearer "+os.Getenv("TELEGRAM_MC_COMMAND_TOKEN") {
				t.Error("wrong route")
			}
			result = `{"success":true,"data":{"reply":{"text":"online"}}}`
		case "sendMessage":
			var msg struct {
				Text  string
				Chat  string `json:"chat_id"`
				Reply struct {
					ID int `json:"message_id"`
				} `json:"reply_parameters"`
			}
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil || msg.Chat != "-3" || msg.Text != "online" || msg.Reply.ID != 11 {
				t.Error(msg, err)
			}
			sends.Add(1)
			result = `{"ok":true,"result":{"message_id":12}}`
			cancel()
		default:
			t.Error("unexpected request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(result)), Header: make(http.Header), Request: r}, nil
	})
	if err := run(ctx, []string{file}); err != nil {
		t.Fatal(err)
	}
	if commands.Load() != 1 || sends.Load() != 1 {
		t.Fatal(commands.Load(), sends.Load())
	}
}
