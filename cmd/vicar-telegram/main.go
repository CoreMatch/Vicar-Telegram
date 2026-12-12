package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/CoreMatch/Vicar-Armorial/bot"
	"github.com/CoreMatch/Vicar-Telegram/telegram"
	"github.com/CoreMatch/Vicar/bridge"
	"github.com/CoreMatch/Vicar/bridgeapi"
)

func run(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: vicar-telegram <config.json>")
	}
	var config bridge.Config
	var extensions struct {
		bot.Config
		Telegram struct {
			TokenEnv string `json:"tokenEnv"`
		} `json:"telegram"`
	}
	if err := bridge.LoadConfig(args[0], &config, &extensions); err != nil {
		return err
	}
	token, err := bridgeapi.Env(extensions.Telegram.TokenEnv)
	if err != nil {
		return err
	}
	adapter, err := telegram.New(ctx, token)
	if err != nil {
		return err
	}
	return bot.Serve(ctx, config, extensions.Config, adapter)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		slog.Error("Telegram bridge stopped", "error", err)
		os.Exit(1)
	}
}
