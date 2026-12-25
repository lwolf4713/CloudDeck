//go:build !windows

package main

import (
	"log"
	"os"
	"os/signal"
	"syscall"
)

func startupLog(msg string)         { log.Printf("[startup] %s", msg) }
func showFatal(msg string)          { log.Fatalf("FATAL: %s", msg) }
func acquireSingleInstance() bool   { return true }
func focusExistingInstance() bool   { return false }

func runDesktopUI(url string, store *Store) {
	log.Printf("CloudDeck v%s running at %s (press Ctrl+C to quit)", AppVersion, url)
	sigC := make(chan os.Signal, 1)
	signal.Notify(sigC, syscall.SIGINT, syscall.SIGTERM)
	<-sigC
}
