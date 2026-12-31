package webui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"clipdrop/desktop/internal/client"
	"clipdrop/desktop/internal/clipboard"
	"clipdrop/desktop/internal/config"
	"clipdrop/desktop/internal/transfer"
)

func TestServerAuthAndDesktopInviteFlow(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg, _, err := config.LoadOrCreate(cfgPath, "WinPC", "http://127.0.0.1:8787", filepath.Join(dir, "dl"))
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	xfer, err := transfer.NewManager(cfg.Receive.DownloadDir, 24, 50)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer xfer.Close()

	cli, err := client.New(cfg, &clipboard.NoopWriter{}, xfer)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}

	srv, err := Start(cli, cfgPath, nil, nil)
	if err != nil {
		t.Fatalf("webui.Start: %v", err)
	}
	defer srv.Close()

	// 1. Unauthenticated request to /api/local/state must be rejected with 401
	resp, err := http.Get(srv.BaseURL() + "/api/local/state")
	if err != nil {
		t.Fatalf("GET state: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// 2. Authenticated invite generation & join on a second config
	req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/local/invite-desktop", nil)
	req.Header.Set("X-UI-Token", srv.uiToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST invite-desktop: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for invite-desktop, got %d", resp.StatusCode)
	}
	var invOut struct {
		OK         bool   `json:"ok"`
		InviteCode string `json:"inviteCode"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&invOut); err != nil {
		t.Fatalf("decode invite: %v", err)
	}
	if !strings.HasPrefix(invOut.InviteCode, "clipdrop-pc://") {
		t.Fatalf("unexpected invite code: %s", invOut.InviteCode)
	}

	// Apply invite code to a second desktop config (simulating Linux joining Windows)
	linuxCfg, err := config.NewDefault("UbuntuPC", "http://127.0.0.1:9999", dir)
	if err != nil {
		t.Fatalf("NewDefault linux: %v", err)
	}
	if err := linuxCfg.ApplyDesktopInviteCode(invOut.InviteCode); err != nil {
		t.Fatalf("ApplyDesktopInviteCode: %v", err)
	}
	if linuxCfg.Pairing.RoomID != cfg.Pairing.RoomID || linuxCfg.Pairing.Key != cfg.Pairing.Key || linuxCfg.Pairing.PCAuthToken != cfg.Pairing.PCAuthToken {
		t.Fatalf("paired room credentials mismatch after join")
	}

	// 3. Reject cross-origin POST even with valid token
	badReq, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/api/local/clear-history", bytes.NewReader(nil))
	badReq.Header.Set("X-UI-Token", srv.uiToken)
	badReq.Header.Set("Origin", "https://evil.example")
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatalf("cross-origin request: %v", err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin request, got %d", badResp.StatusCode)
	}
}
