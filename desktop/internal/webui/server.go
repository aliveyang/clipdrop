package webui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"clipdrop/desktop/internal/autostart"
	"clipdrop/desktop/internal/client"
	"clipdrop/desktop/internal/config"
)

//go:embed assets/*
var assetsFS embed.FS

const cookieName = "clipdrop_ui"

type Server struct {
	cli       *client.Client
	cfgPath   string
	uiToken   string
	wakeToken string
	listener  net.Listener
	httpSrv   *http.Server
	onWake    func()
	onChanged func()
}

func randomToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func Start(cli *client.Client, cfgPath string, onWake func(), onChanged func()) (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{
		cli:       cli,
		cfgPath:   cfgPath,
		uiToken:   randomToken(24),
		wakeToken: randomToken(24),
		listener:  ln,
		onWake:    onWake,
		onChanged: onChanged,
	}

	subFS, err := fs.Sub(assetsFS, "assets")
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	fileSrv := http.FileServer(http.FS(subFS))

	mux := http.NewServeMux()
	mux.HandleFunc("/api/local/wake", s.handleWake)
	mux.HandleFunc("/api/local/state", s.requireAuth(s.handleState))
	mux.HandleFunc("/api/local/send-text", s.requireAuth(s.handleSendText))
	mux.HandleFunc("/api/local/send-clipboard", s.requireAuth(s.handleSendClipboard))
	mux.HandleFunc("/api/local/send-file", s.requireAuth(s.handleSendFile))
	mux.HandleFunc("/api/local/accept-file", s.requireAuth(s.handleAcceptFile))
	mux.HandleFunc("/api/local/dismiss-file", s.requireAuth(s.handleDismissFile))
	mux.HandleFunc("/api/local/cancel-offer", s.requireAuth(s.handleCancelOffer))
	mux.HandleFunc("/api/local/invite-desktop", s.requireAuth(s.handleInviteDesktop))
	mux.HandleFunc("/api/local/join-desktop", s.requireAuth(s.handleJoinDesktop))
	mux.HandleFunc("/api/local/rotate-room", s.requireAuth(s.handleRotateRoom))
	mux.HandleFunc("/api/local/settings", s.requireAuth(s.handleSettings))
	mux.HandleFunc("/api/local/open-dir", s.requireAuth(s.handleOpenDir))
	mux.HandleFunc("/api/local/copy-history", s.requireAuth(s.handleCopyHistory))
	mux.HandleFunc("/api/local/clear-history", s.requireAuth(s.handleClearHistory))
	mux.HandleFunc("/api/local/diagnostics", s.requireAuth(s.handleDiagnostics))
	mux.HandleFunc("/api/diagnostics", s.handleDiagnostics)

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !s.isValidHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/" {
			if tok := r.URL.Query().Get("t"); tok != "" && constEq(tok, s.uiToken) {
				http.SetCookie(w, &http.Cookie{
					Name:     cookieName,
					Value:    s.uiToken,
					Path:     "/",
					HttpOnly: true,
					SameSite: http.SameSiteStrictMode,
				})
				http.Redirect(w, r, "/", http.StatusFound)
				return
			}
		}
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none';")
		w.Header().Set("Cache-Control", "no-store")
		fileSrv.ServeHTTP(w, r)
	})

	s.httpSrv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = s.httpSrv.Serve(ln)
	}()
	return s, nil
}

func (s *Server) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	if !s.isValidHost(r.Host) {
		http.Error(w, "forbidden host", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = json.NewEncoder(w).Encode(s.cli.Diagnostics())
}

func (s *Server) BaseURL() string {
	return "http://" + s.listener.Addr().String()
}

func (s *Server) EntryURL() string {
	return fmt.Sprintf("%s/?t=%s", s.BaseURL(), s.uiToken)
}

func (s *Server) WakeURL() string {
	return fmt.Sprintf("%s/api/local/wake?t=%s", s.BaseURL(), s.wakeToken)
}

func (s *Server) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.httpSrv.Shutdown(ctx)
}

func (s *Server) isValidHost(host string) bool {
	return host == s.listener.Addr().String()
}

func constEq(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *Server) isAuthorized(r *http.Request) bool {
	if !s.isValidHost(r.Host) {
		return false
	}
	if tok := r.Header.Get("X-UI-Token"); tok != "" && constEq(tok, s.uiToken) {
		return true
	}
	if c, err := r.Cookie(cookieName); err == nil && constEq(c.Value, s.uiToken) {
		return true
	}
	return false
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.isAuthorized(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "本地会话未授权，请从托盘重新打开"})
			return
		}
		// Reject cross-origin requests even with cookie
		if origin := r.Header.Get("Origin"); origin != "" && origin != s.BaseURL() {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "forbidden origin"})
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleWake(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !s.isValidHost(r.Host) || !constEq(r.URL.Query().Get("t"), s.wakeToken) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if s.onWake != nil {
		go s.onWake()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	cfg := s.cli.Config()
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	devices, _ := s.cli.FetchRoomStatus(ctx)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"status":         s.cli.Status(),
		"deviceId":       cfg.Device.DeviceID,
		"deviceName":     cfg.Device.Name,
		"roomId":         cfg.Pairing.RoomID,
		"pairingUrl":     cfg.PairingURL(),
		"relayUrl":       cfg.ActiveRelayURL(),
		"downloadDir":    cfg.Receive.DownloadDir,
		"fileAction":     cfg.Receive.FileAction,
		"notifyOnReceive": cfg.Receive.NotifyOnReceive,
		"dnd":            s.cli.IsDND(),
		"autostart":      autostart.IsEnabled(),
		"onboardingDone": cfg.Startup.OnboardingCompleted,
		"devices":        devices,
		"history":        s.cli.History(),
		"incomingOffers": s.cli.IncomingOffers(),
		"outgoingOffers": s.cli.OutgoingOffers(),
	})
}

func (s *Server) handleSendText(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var body struct {
		Text           string `json:"text"`
		TargetDeviceID string `json:"targetDeviceId"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 512*1024)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	res, err := s.cli.SendText(r.Context(), body.Text, body.TargetDeviceID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "delivered": res.Delivered, "totalTargets": res.TotalTargets})
}

func (s *Server) handleSendClipboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var body struct {
		TargetDeviceID string `json:"targetDeviceId"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
	res, err := s.cli.SendClipboard(r.Context(), body.TargetDeviceID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "delivered": res.Delivered, "totalTargets": res.TotalTargets})
}

func (s *Server) handleSendFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 205*1024*1024)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "解析上传文件失败"})
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "未选择文件"})
		return
	}
	defer file.Close()

	tmpDir, err := os.MkdirTemp("", "clipdrop-up-*")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	safeBase := filepath.Base(header.Filename)
	if safeBase == "" || safeBase == "." || safeBase == "/" {
		safeBase = "upload.bin"
	}
	tmpPath := filepath.Join(tmpDir, safeBase)
	dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if _, err := io.Copy(dst, file); err != nil {
		_ = dst.Close()
		_ = os.RemoveAll(tmpDir)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	_ = dst.Close()

	targetDeviceID := r.FormValue("targetDeviceId")
	// tmpDir ownership transfers to cli.OfferFile so peers can download on demand until expiry/cancel.
	res, err := s.cli.OfferFile(r.Context(), tmpPath, targetDeviceID, tmpDir)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"fileId":       res.FileID,
		"delivered":    res.Delivered,
		"totalTargets": res.TotalTargets,
	})
}

func (s *Server) handleAcceptFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var body struct {
		FileID string `json:"fileId"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil || body.FileID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少 fileId"})
		return
	}
	if err := s.cli.AcceptIncomingOffer(r.Context(), body.FileID); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDismissFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var body struct {
		FileID string `json:"fileId"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil || body.FileID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少 fileId"})
		return
	}
	s.cli.DismissIncomingOffer(body.FileID)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCancelOffer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var body struct {
		FileID string `json:"fileId"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil || body.FileID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少 fileId"})
		return
	}
	if err := s.cli.CancelOutgoingOffer(r.Context(), body.FileID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleInviteDesktop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	cfg := s.cli.Config()
	code, err := cfg.DesktopInviteCode()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "inviteCode": code})
}

func (s *Server) handleJoinDesktop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var body struct {
		InviteCode string `json:"inviteCode"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	cfg := s.cli.Config()
	if err := cfg.ApplyDesktopInviteCode(body.InviteCode); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := config.Save(s.cfgPath, &cfg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := s.cli.ReloadConfig(&cfg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if s.onChanged != nil {
		s.onChanged()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "roomId": cfg.Pairing.RoomID})
}

func (s *Server) handleRotateRoom(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	// Best-effort revoke old room before rotating
	revokeCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	_ = s.cli.RevokeRoom(revokeCtx)
	cancel()

	cfg := s.cli.Config()
	if err := cfg.RotateRoom(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := config.Save(s.cfgPath, &cfg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := s.cli.ReloadConfig(&cfg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if s.onChanged != nil {
		s.onChanged()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "roomId": cfg.Pairing.RoomID, "pairingUrl": cfg.PairingURL()})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var body struct {
		DeviceName      *string `json:"deviceName"`
		RelayURL        *string `json:"relayUrl"`
		FileAction      *string `json:"fileAction"`
		NotifyOnReceive *bool   `json:"notifyOnReceive"`
		DND             *bool   `json:"dnd"`
		Autostart       *bool   `json:"autostart"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}

	cfg := s.cli.Config()
	needReconnect := false
	if body.DeviceName != nil && strings.TrimSpace(*body.DeviceName) != "" {
		name := strings.TrimSpace(*body.DeviceName)
		if name != cfg.Device.Name {
			cfg.Device.Name = name
			needReconnect = true
		}
	}
	if body.RelayURL != nil {
		u := strings.TrimRight(strings.TrimSpace(*body.RelayURL), "/")
		if u != "" && (strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")) && u != cfg.ActiveRelayURL() {
			cfg.Transport.CustomRelayURL = u
			cfg.Transport.RelayMode = "custom"
			needReconnect = true
		}
	}
	if body.FileAction != nil && (*body.FileAction == "clipboard_file" || *body.FileAction == "copy_path") {
		cfg.Receive.FileAction = *body.FileAction
	}
	if body.NotifyOnReceive != nil {
		cfg.Receive.NotifyOnReceive = *body.NotifyOnReceive
	}
	if body.DND != nil {
		cfg.Startup.DndPaused = *body.DND
		s.cli.SetDND(*body.DND)
	}
	if body.Autostart != nil {
		if err := autostart.SetEnabled(*body.Autostart); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "开机自启设置失败: " + err.Error()})
			return
		}
		cfg.Startup.LaunchAtLoginSilent = *body.Autostart
	}

	if err := config.Save(s.cfgPath, &cfg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := s.cli.ApplyConfig(&cfg, needReconnect); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if s.onChanged != nil {
		s.onChanged()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleOpenDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if err := OpenDirectory(s.cli.Config().Receive.DownloadDir); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCopyHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	if err := s.cli.CopyHistoryItem(body.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleClearHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	s.cli.ClearHistory()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
