package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rs/zerolog"

	"github.com/dknr/ragecore"
)

func main() {
	configPath := flag.String("config", "config.json", "path to the configuration file")
	scriptsDir := flag.String("scripts", "scripts", "directory containing .lua scripts")
	debugScript := flag.String("debug-script", "", "debug harness: load only this script and dispatch one message, then exit (no login)")
	debugMessage := flag.String("debug-message", "", "debug harness: message body to dispatch to -debug-script")
	flag.Parse()

	if *debugScript != "" {
		if *debugMessage == "" {
			fmt.Fprintln(os.Stderr, "-debug-script requires -debug-message")
			os.Exit(2)
		}
		if err := runDebugScript(*debugScript, *debugMessage); err != nil {
			fmt.Fprintf(os.Stderr, "debug harness: %v\n", err)
			os.Exit(1)
		}
		return
	}

	cfg, sections, err := LoadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to load config: %v\n", err)
		os.Exit(1)
	}

	log := zerolog.New(zerolog.NewConsoleWriter(func(w *zerolog.ConsoleWriter) {
		w.TimeFormat = time.StampMilli
	})).With().Timestamp().Logger()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	bot, err := ragecore.New(ctx, cfg, log)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to start bot")
	}

	engine := NewEngine(bot, log)
	engine.SetScriptConfig(sections)
	if err := engine.LoadDir(*scriptsDir); err != nil {
		log.Fatal().Err(err).Msg("Failed to load scripts")
	}

	// SIGHUP reloads scripts; a failed reload keeps the running set.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
				// Re-read the luabot config sections (connection settings
				// still require a restart) and reload scripts with them.
				_, newSections, err := LoadConfig(*configPath)
				if err != nil {
					log.Error().Err(err).Msg("Config reload failed; keeping current config and scripts")
					continue
				}
				engine.SetScriptConfig(newSections)
				if err := engine.LoadDir(*scriptsDir); err != nil {
					log.Error().Err(err).Msg("Script reload failed; keeping current scripts")
				}
			}
		}
	}()

	// OnMessage skips the bot's own sends; OnEvent sees everything.
	bot.OnMessage(engine.DispatchMessage)
	bot.OnEvent(engine.DispatchEvent)

	if err := bot.Run(ctx); err != nil {
		log.Fatal().Err(err).Msg("Bot failed")
	}
}
