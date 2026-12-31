package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"monsdvm/internal/brandmeister"
	"monsdvm/internal/config"
	"monsdvm/internal/engine"
	"monsdvm/internal/persist"
	"monsdvm/internal/update"
	"monsdvm/internal/web"
)

// Set by the Makefile. The version decides about updates; the commit is only shown.
var (
	version = "0.9"
	commit  = ""
)

// versionText starts with "MonsDVM <version>": the updater of the running version
// reads that before it installs this one.
func versionText() string {
	if commit == "" {
		return "MonsDVM " + version
	}
	return fmt.Sprintf("MonsDVM %s (%s)", version, commit)
}

func main() {
	var (
		configPath  = flag.String("config", "/etc/monsdvm/monsdvm.json", "Path to MonsDVM JSON configuration file")
		importMMDVM = flag.String("import-mmdvm", "", "Import WPSD/Pi-Star /etc/mmdvmhost INI file")
		importDMRGW = flag.String("import-dmrgw", "", "Import WPSD/Pi-Star /etc/dmrgateway INI file")
		importBMAPI = flag.String("import-bmapi", "", "Import WPSD /etc/bmapi.key INI file for BrandMeister API v2")
		writeConfig = flag.String("write-config", "", "Write imported/default config to JSON path and exit")
		listenAddr  = flag.String("listen", "", "Override web dashboard listen address (e.g. :80 or :8080)")
		mockModem   = flag.Bool("mock-modem", false, "Use built-in virtual MMDVM_HS_Dual_Hat mock modem (for dev/testing)")
		noOLED      = flag.Bool("no-oled", false, "Disable hardware I2C OLED output (keeps virtual OLED mirror)")
		showVersion = flag.Bool("version", false, "Print version and exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Println(versionText())
		return
	}

	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	// Before anything that could fail in a new version: this puts the previous
	// one back if the new one keeps failing.
	var updater *update.System
	if *writeConfig == "" {
		persist.ConfigFile, _ = filepath.Abs(*configPath)
		updater = update.NewSystem(version, *configPath)
		updater.Boot()
		log.Print(versionText())
	}

	var (
		cfg *config.Config
		err error
	)

	if *importMMDVM != "" || *importDMRGW != "" {
		cfg, err = config.ImportWPSD(*importMMDVM, *importDMRGW)
		if err != nil {
			log.Fatalf("Failed to import WPSD INI files: %v", err)
		}
		log.Printf("Imported WPSD config for %s (ID %d, %d networks)", cfg.General.Callsign, cfg.General.ID, len(cfg.Networks))
		bmKeyPath := *importBMAPI
		if bmKeyPath == "" {
			if _, stErr := os.Stat("/etc/bmapi.key"); stErr == nil {
				bmKeyPath = "/etc/bmapi.key"
			}
		}
		if bmKeyPath != "" {
			if key, kErr := brandmeister.LoadAPIKeyFromINI(bmKeyPath); kErr == nil && key != "" {
				cfg.Web.BrandMeisterKey = key
				log.Printf("Imported BrandMeister API v2 key from %s", bmKeyPath)
			}
		}
	} else if _, statErr := os.Stat(*configPath); statErr == nil {
		cfg, err = config.LoadJSON(*configPath)
		if err != nil {
			log.Fatalf("Failed to load config %s: %v", *configPath, err)
		}
	} else {
		log.Printf("Config %s not found; starting with defaults (Lonestar Dual Hat + SSD1306 OLED)", *configPath)
		cfg = config.DefaultConfig()
	}

	if *listenAddr != "" {
		cfg.Web.ListenAddr = *listenAddr
	}
	if *writeConfig != "" {
		if err := config.SaveJSON(*writeConfig, cfg); err != nil {
			log.Fatalf("Failed to write config %s: %v", *writeConfig, err)
		}
		log.Printf("Wrote MonsDVM config to %s", *writeConfig)
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	eng := engine.New(cfg, engine.Options{
		ConfigPath: *configPath,
		Version:    version,
		MockModem:  *mockModem,
		DisableI2C: *noOLED,
		Updater:    updater,
	})

	if err := eng.Start(ctx); err != nil {
		log.Fatalf("Engine startup failed: %v", err)
	}

	webSrv := web.NewServer(eng, cfg.Web.ListenAddr)
	eng.StartLink(ctx, webSrv.RemoteHandler()) // also without the web interface
	if cfg.Web.Enable {
		go func() {
			log.Printf("Web dashboard listening on http://%s", cfg.Web.ListenAddr)
			if err := webSrv.Start(ctx); err != nil && ctx.Err() == nil {
				log.Printf("Web server error: %v", err)
			}
		}()
	}

	shutdown := func() {
		cancel()
		shCtx, shCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = webSrv.Shutdown(shCtx)
		shCancel()
		eng.Stop()
	}
	updater.Shutdown = shutdown
	eng.StartUpdates(ctx, func() bool { return !cfg.Web.Enable || webSrv.Listening() })

	go limitLog(ctx, os.Stderr, maxLogBytes)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	for sig := range sigCh {
		switch sig {
		case syscall.SIGHUP:
			log.Printf("Received SIGHUP; reloading config from %s", *configPath)
			if err := eng.ReloadConfig(); err != nil {
				log.Printf("Could not reload %s: %v", *configPath, err)
			}
		case syscall.SIGINT, syscall.SIGTERM:
			log.Printf("Received %s; shutting down MonsDVM gracefully...", sig)
			shutdown()
			log.Printf("MonsDVM exited cleanly.")
			return
		}
	}
}
