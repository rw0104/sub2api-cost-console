// Package sysutil provides system-level utilities for process management.
package sysutil

import (
	"log"
	"os"
	"strings"
	"sync"
	"time"
)

var (
	reloadMu   sync.RWMutex
	reloadHook func() error
)

// SetSupervisorReloadFunc registers a zero-downtime reload callback provided by
// the in-process blue-green supervisor worker runtime.
func SetSupervisorReloadFunc(fn func() error) {
	reloadMu.Lock()
	reloadHook = fn
	reloadMu.Unlock()
}

// HasSupervisorReload reports whether the current process can trigger a
// zero-downtime supervisor reload without exiting PID 1 / MainPID.
func HasSupervisorReload() bool {
	reloadMu.RLock()
	ok := reloadHook != nil
	reloadMu.RUnlock()
	return ok
}

// RestartService defers to the desktop shell for managed sidecars, requests a
// worker switch under the built-in supervisor, and uses the platform fallback
// when running standalone.
func RestartService() error {
	if desktopModeEnabled() {
		log.Println("Desktop supervisor requested; exiting so the managed backend can restart")
		go func() {
			time.Sleep(100 * time.Millisecond)
			os.Exit(0)
		}()
		return nil
	}

	reloadMu.RLock()
	fn := reloadHook
	reloadMu.RUnlock()

	if fn != nil {
		log.Println("Initiating zero-downtime blue-green worker reload via supervisor...")
		return fn()
	}

	return fallbackRestartService()
}

func desktopModeEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("SUB2API_DESKTOP"))) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}

// IsDesktopMode reports whether the backend is supervised by the Tauri
// desktop shell. Desktop builds must not use the server's in-place updater;
// the shell owns signed core updates and the restart lifecycle.
func IsDesktopMode() bool {
	return desktopModeEnabled()
}

// RestartServiceAsync is a fire-and-forget version of RestartService.
func RestartServiceAsync() {
	if err := RestartService(); err != nil {
		log.Printf("Service restart failed: %v", err)
		log.Println("Please restart the service manually (e.g. sudo systemctl restart sub2api)")
	}
}
