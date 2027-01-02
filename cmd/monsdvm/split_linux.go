package main

import (
	"context"
	"log"
	"os"
	"path/filepath"

	"monsdvm/internal/rootpart"
	"monsdvm/internal/update"
)

// split starts the worker and stays in the root part, if this is the service. In the
// worker it returns the connection to the root part.
func split(configPath string) parts {
	if rootpart.IsWorker() {
		c, err := rootpart.Connect(func() {
			log.Print("The root part has ended; this process ends too")
			os.Exit(1)
		})
		if err != nil {
			log.Fatalf("No connection to the root part: %v", err)
		}
		log.Printf("Running as user %d without root rights", os.Getuid())
		return parts{updater: c, system: c, alpine: c.System(), onRestart: func(f func()) { c.Shutdown = f }}
	}
	if !rootpart.Possible(configPath) {
		return whole(filepath.Dir(configPath))
	}
	// First of all, as in whole.
	rootpart.Migrate(configPath)
	u := update.NewSystem(version, rootpart.StateDir)
	u.Boot()
	log.Print(versionText())
	sys := update.OpenSystem(version)
	rootpart.ImportWiFi()
	rootpart.Run(u, sys, configPath, func() { limitLog(context.Background(), os.Stderr, maxLogBytes) })
	return parts{}
}
