package main

import (
	"os"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

func setupLogger() {
	// Use ConsoleWriter for human-friendly output, or JSON for production if needed.
	// User asked for "better lib", zerolog console output is nice.
	log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: time.RFC3339})

	lvl := strings.ToLower(*logLevelFlag)
	// Default to info
	zLvl := zerolog.InfoLevel

	switch lvl {
	case "debug":
		zLvl = zerolog.DebugLevel
	case "warn":
		zLvl = zerolog.WarnLevel
	case "error":
		zLvl = zerolog.ErrorLevel
	}

	zerolog.SetGlobalLevel(zLvl)
	log.Info().Str("level", zLvl.String()).Msg("Logger initialized")
}

var debugCats = map[string]bool{"rtp": true, "webrtc": true} // Removed "codec" from debug to see it in info

// logBridge replaces the old helper using zerolog
func logBridge(category, msg string, args ...interface{}) {
	var ev *zerolog.Event
	switch {
	case debugCats[category]:
		ev = log.Debug()
	case category == "error":
		ev = log.Error()
	case category == "fatal":
		ev = log.Fatal()
	default:
		ev = log.Info()
	}

	if len(args) > 0 {
		ev.Str("comp", category).Msgf(msg, args...)
	} else {
		ev.Str("comp", category).Msg(msg)
	}
}
