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

	"clipdrop/desktop/internal/autostart"
	"clipdrop/desktop/internal/client"
	"clipdrop/desktop/internal/clipboard"
	"clipdrop/desktop/internal/config"
	"clipdrop/desktop/internal/protocol"
	"clipdrop/desktop/internal/singleinstance"
	"clipdrop/desktop/internal/transfer"
	"clipdrop/desktop/internal/tray"
	"clipdrop/desktop/internal/webui"
)

const version = "0.3.0-gui"

func main() {
	var (
		flagVersion     = flag.Bool("version", false, "print version and exit")
		flagHeadless    = flag.Bool("headless", false, "run without GUI tray or local WebUI")
		flagSilent      = flag.Bool("silent", false, "start silently into system tray without opening window")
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
		fmt.Printf("clipdrop %s (cross-platform)\n", version)
		return
	}

	if envRelay := os.Getenv("CLIPDROP_RELAY"); envRelay != "" && *flagRelayURL == "" {
		*flagRelayURL = envRelay
	}

	cfgPath := *flagConfigPath
	if cfgPath == "" {
		var err error
		cfgPath, err = config.DefaultPath()
		if err != nil {
			log.Fatalf("config path error: %v", err)
		}
	}

	cfg, created, err := config.LoadOrCreate(cfgPath, *flagDeviceName, *flagRelayURL, *flagSaveDir)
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

	// Single-instance guard in interactive GUI mode: wake existing window instead of spawning duplicates
	var instLock singleinstance.Lock
	if !*flagHeadless && !*flagRevoke {
		var primary bool
		instLock, primary = singleinstance.Acquire("ClipDropSingleInstance")
		if !primary {
			_ = singleinstance.TryWakeExisting()
			return
		}
		defer instLock.Release()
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
	defer cli.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *flagRevoke {
		if err := cli.RevokeRoom(ctx); err != nil {
			log.Fatalf("revoke failed: %v", err)
		}
		fmt.Println("room revoked")
		return
	}

	var trayCtrl tray.Controller
	if !*flagHeadless {
		trayCtrl = tray.New()
		var uiSrv *webui.Server
		openUI := func() {
			if uiSrv != nil {
				_ = webui.OpenAppWindow(uiSrv.EntryURL())
			}
		}

		uiSrv, err = webui.Start(cli, cfgPath, openUI, func() {
			if trayCtrl != nil {
				trayCtrl.SetStatus(cli.Status(), buildTooltip(cli))
			}
		})
		if err != nil {
			log.Printf("webui start failed (continuing headless): %v", err)
		} else {
			defer uiSrv.Close()
			if instLock != nil {
				instLock.SaveWakeURL(uiSrv.WakeURL())
			}
		}

		trayErr := trayCtrl.Start(ctx, tray.Callbacks{
			OnOpenUI: openUI,
			OnSendClipboard: func() {
				sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				defer cancel()
				if res, err := cli.SendClipboard(sendCtx, ""); err != nil {
					trayCtrl.Notify("发送剪贴板失败", err.Error())
				} else {
					trayCtrl.Notify("剪贴板已发送", fmt.Sprintf("已送达 %d 台在线设备", res.Delivered))
				}
			},
			OnOpenDir: func() {
				_ = webui.OpenDirectory(cli.Config().Receive.DownloadDir)
			},
			OnToggleDND: func() {
				next := !cli.IsDND()
				c := cli.Config()
				c.Startup.DndPaused = next
				_ = cli.ApplyConfig(&c, false)
				_ = config.Save(cfgPath, &c)
				trayCtrl.SetStatus(cli.Status(), buildTooltip(cli))
			},
			OnToggleAuto: func() {
				next := !autostart.IsEnabled()
				if err := autostart.SetEnabled(next); err == nil {
					c := cli.Config()
					c.Startup.LaunchAtLoginSilent = next
					_ = cli.ApplyConfig(&c, false)
					_ = config.Save(cfgPath, &c)
				}
			},
			OnQuit:      stop,
			IsDND:       cli.IsDND,
			IsAutostart: autostart.IsEnabled,
		})
		if trayErr == nil {
			defer trayCtrl.Close()
		}

		// Open control panel automatically unless --silent was passed (e.g. autostart at login)
		if !*flagSilent && uiSrv != nil {
			go func() {
				time.Sleep(250 * time.Millisecond)
				openUI()
			}()
		}
	}

	cli.OnText = func(text string, createdTs int64) {
		log.Printf("RECEIVED_TEXT len=%d createdTs=%d", len(text), createdTs)
		if trayCtrl != nil && cli.Config().Receive.NotifyOnReceive {
			preview := text
			if r := []rune(preview); len(r) > 40 {
				preview = string(r[:40]) + "…"
			}
			trayCtrl.Notify("已收到文字并写入剪贴板", preview)
		}
	}
	cli.OnFileOffer = func(offer client.IncomingOffer) {
		log.Printf("FILE_OFFER fileId=%s name=%s size=%d from=%s", offer.FileID, offer.Name, offer.Size, offer.SenderName)
		if trayCtrl != nil && !cli.IsDND() && cli.Config().Receive.NotifyOnReceive {
			from := offer.SenderName
			if from == "" {
				from = "其他设备"
			}
			trayCtrl.Notify("收到待接收文件（请打开窗口确认）", fmt.Sprintf("%s (%s) · 来自 %s", offer.Name, formatBytes(offer.Size), from))
		}
	}
	cli.OnFile = func(savedPath string, meta protocol.PlaintextFileMeta) {
		if trayCtrl != nil && !cli.IsDND() && cli.Config().Receive.NotifyOnReceive {
			trayCtrl.Notify("文件已接收（可直接 Ctrl+V）", filepath.Base(savedPath))
		}
	}
	cli.OnStatus = func(s string) {
		log.Printf("STATUS: %s", s)
		if trayCtrl != nil {
			trayCtrl.SetStatus(s, buildTooltip(cli))
		}
	}

	log.Printf("connecting relay=%s roomId=%s saveDir=%s", cfg.ActiveRelayURL(), cfg.Pairing.RoomID, cfg.Receive.DownloadDir)
	if err := cli.Run(ctx); err != nil && ctx.Err() == nil {
		log.Fatalf("fatal: %v", err)
	}
	log.Printf("clipdrop exited cleanly")
}

func buildTooltip(cli *client.Client) string {
	statusText := map[string]string{
		"online":       "在线",
		"connecting":   "连接中",
		"locked":       "锁屏",
		"offline":      "离线",
		"unauthorized": "鉴权失败",
	}[cli.Status()]
	if statusText == "" {
		statusText = cli.Status()
	}
	if cli.IsDND() {
		statusText += " · 免打扰"
	}
	return fmt.Sprintf("跨端快投 (%s) · %s", cli.Config().Device.Name, statusText)
}

func formatBytes(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
