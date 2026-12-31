package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"clipdrop/desktop/internal/client"
	"clipdrop/desktop/internal/clipboard"
	"clipdrop/desktop/internal/config"
	"clipdrop/desktop/internal/transfer"
)

const version = "0.1.0-m3"

func main() {
	var (
		flagVersion     = flag.Bool("version", false, "print version and exit")
		flagHeadless    = flag.Bool("headless", false, "run without GUI tray")
		flagRelayURL    = flag.String("relay-url", "", "override relay base URL")
		flagSaveDir     = flag.String("save-dir", "", "override download save directory")
		flagConfigPath  = flag.String("config", "", "path to config.json")
		flagDeviceName  = flag.String("device-name", "", "override device display name")
		flagNoClipboard = flag.Bool("no-clipboard", false, "disable real OS clipboard writes (safe test mode)")
		flagPrintQR     = flag.Bool("print-qr", false, "print pairing URL once and exit")
		flagRevoke      = flag.Bool("revoke", false, "revoke current room on relay and exit")
	)
	flag.Parse()

	if *flagVersion {
		fmt.Printf("clipdrop %s (relay_only)\n", version)
		return
	}

	if envRelay := os.Getenv("CLIPDROP_RELAY"); envRelay != "" && *flagRelayURL == "" {
		*flagRelayURL = envRelay
	}

	cfg, created, err := config.LoadOrCreate(*flagConfigPath, *flagDeviceName, *flagRelayURL, *flagSaveDir)
	if err != nil {
		log.Fatalf("config error: %v", err)
	}
	if created {
		log.Printf("initialized new roomId=%s deviceId=%s", cfg.Pairing.RoomID, cfg.Device.DeviceID)
	}

	if *flagPrintQR {
		// Explicitly requested by user; never logged automatically.
		fmt.Println(cfg.PairingURL())
		return
	}

	xfer, err := transfer.NewManager(cfg.Receive.DownloadDir, cfg.Cache.PartTTLHours, cfg.Cache.PartMaxMB)
	if err != nil {
		log.Fatalf("transfer manager error: %v", err)
	}
	defer xfer.Close()

	if removed, err := xfer.CleanupStaleParts(time.Now()); err == nil && removed > 0 {
		log.Printf("cleaned up %d stale .part file(s)", removed)
	}

	var clipWriter clipboard.Writer
	if *flagNoClipboard {
		clipWriter = &clipboard.NoopWriter{}
	} else {
		clipWriter = clipboard.NewPlatformWriter()
	}
	defer clipWriter.Close()

	cli, err := client.New(cfg, clipWriter, xfer)
	if err != nil {
		log.Fatalf("client init error: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *flagRevoke {
		if err := cli.RevokeRoom(ctx); err != nil {
			log.Fatalf("revoke failed: %v", err)
		}
		fmt.Println("room revoked")
		return
	}

	cli.OnText = func(text string, createdTs int64) {
		log.Printf("RECEIVED_TEXT len=%d createdTs=%d", len(text), createdTs)
	}
	cli.OnStatus = func(s string) {
		log.Printf("STATUS: %s", s)
	}

	if !*flagHeadless {
		log.Printf("running clipdrop %s (use --headless for CLI/service mode; GUI tray integration pending Phase 1b)", version)
	}
	log.Printf("connecting relay=%s roomId=%s saveDir=%s", cfg.ActiveRelayURL(), cfg.Pairing.RoomID, cfg.Receive.DownloadDir)

	if err := cli.Run(ctx); err != nil && ctx.Err() == nil {
		log.Fatalf("fatal: %v", err)
	}
	log.Printf("clipdrop exited cleanly")
}
