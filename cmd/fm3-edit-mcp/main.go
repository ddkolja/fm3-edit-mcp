// Command fm3-edit-mcp is the MCP (stdio) server for Fractal Audio FM3.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"

	mcpserver "github.com/nikolai/fm3-edit-mcp/internal/mcpserver"
)

func main() {
	port := flag.String("port", "", "serial device path (empty = auto-detect /dev/tty.usbmodem*)")
	verbose := flag.Bool("v", false, "debug logging")
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	app := mcpserver.New(log, *port)
	if err := app.Serve(context.Background()); err != nil {
		log.Error("server stopped", "err", err)
		os.Exit(1)
	}
}
