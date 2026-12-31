package config

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// BuildDefaultRelayURL can be overridden at build time via:
// -ldflags "-X clipdrop/desktop/internal/config.BuildDefaultRelayURL=https://your-worker.workers.dev"
var BuildDefaultRelayURL = "http://127.0.0.1:8787"

type Config struct {
	Version   int       `json:"version"`
	Device    Device    `json:"device"`
	Pairing   Pairing   `json:"pairing"`
	Transport Transport `json:"transport"`
	Receive   Receive   `json:"receive"`
	Cache     Cache     `json:"cache"`
	Startup   Startup   `json:"startup"`
	Update    Update    `json:"update"`
	LAN       LAN       `json:"lan,omitempty"`
}

type Device struct {
	DeviceID string `json:"deviceId"`
	Name     string `json:"name"`
}

type Pairing struct {
	RoomID       string `json:"roomId"`
	Key          string `json:"key"`
	PCAuthToken  string `json:"pcAuthToken"`
	PWAAuthToken string `json:"pwaAuthToken"`
}

type Transport struct {
	Mode            string `json:"mode"`
	RelayMode       string `json:"relayMode"`
	DefaultRelayURL string `json:"defaultRelayUrl"`
	CustomRelayURL  string `json:"customRelayUrl"`
}

type Receive struct {
	TextAction      string `json:"textAction"`
	FileAction      string `json:"fileAction"`
	NotifyOnReceive bool   `json:"notifyOnReceive"`
	HistoryMaxItems int    `json:"historyMaxItems"`
	DownloadDir     string `json:"downloadDir"`
}

type Cache struct {
	PartTTLHours int `json:"partTtlHours"`
	PartMaxMB    int `json:"partMaxMb"`
}

type Startup struct {
	LaunchAtLoginSilent bool `json:"launchAtLoginSilent"`
	DndPaused           bool `json:"dndPaused"`
	OnboardingCompleted bool `json:"onboardingCompleted"`
}

type Update struct {
	Mode string `json:"mode"`
}

type LAN struct {
	Enabled       bool              `json:"enabled,omitempty"`
	Listen        string            `json:"listen,omitempty"`
	PeerEndpoints map[string]string `json:"peerEndpoints,omitempty"`
}

func randomB64URL(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "clipdrop", "config.json"), nil
}

func DefaultSaveDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", "ClipRelay")
	}
	return filepath.Join(home, "Downloads", "ClipRelay")
}

func NewDefault(deviceName, relayURL, saveDir string) (*Config, error) {
	if deviceName == "" {
		if host, err := os.Hostname(); err == nil && host != "" {
			deviceName = host
		} else {
			deviceName = "Desktop"
		}
	}
	if relayURL == "" {
		relayURL = BuildDefaultRelayURL
	}
	if saveDir == "" {
		saveDir = DefaultSaveDir()
	}
	roomID, err := randomB64URL(16) // 128-bit -> 22 chars
	if err != nil {
		return nil, err
	}
	key, err := randomB64URL(32) // 256-bit -> 43 chars
	if err != nil {
		return nil, err
	}
	authToken, err := randomB64URL(32) // 256-bit -> 43 chars
	if err != nil {
		return nil, err
	}
	pwaToken, err := randomB64URL(32) // 256-bit -> 43 chars
	if err != nil {
		return nil, err
	}
	devID, err := randomB64URL(12)
	if err != nil {
		return nil, err
	}
	return &Config{
		Version: 1,
		Device:  Device{DeviceID: "dev-" + devID, Name: deviceName},
		Pairing: Pairing{RoomID: roomID, Key: key, PCAuthToken: authToken, PWAAuthToken: pwaToken},
		Transport: Transport{
			Mode:            "relay_only",
			RelayMode:       "default",
			DefaultRelayURL: strings.TrimRight(relayURL, "/"),
		},
		Receive: Receive{
			TextAction:      "clipboard_only",
			FileAction:      "clipboard_file",
			NotifyOnReceive: true,
			HistoryMaxItems: 20,
			DownloadDir:     saveDir,
		},
		Cache:   Cache{PartTTLHours: 24, PartMaxMB: 200},
		Startup: Startup{LaunchAtLoginSilent: false, DndPaused: false, OnboardingCompleted: false},
		Update:  Update{Mode: "notify_only"},
	}, nil
}

func LoadOrCreate(cfgPath, deviceName, relayURL, saveDir string) (*Config, bool, error) {
	if cfgPath == "" {
		var err error
		cfgPath, err = DefaultPath()
		if err != nil {
			return nil, false, err
		}
	}
	data, err := os.ReadFile(cfgPath)
	if err == nil {
		var cfg Config
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, false, fmt.Errorf("parse config %s: %w", cfgPath, err)
		}
		if cfg.Receive.FileAction == "" {
			cfg.Receive.FileAction = "clipboard_file"
		}
		if cfg.Pairing.PWAAuthToken == "" {
			if tok, genErr := randomB64URL(32); genErr == nil {
				cfg.Pairing.PWAAuthToken = tok
				_ = Save(cfgPath, &cfg)
			}
		}
		if relayURL != "" {
			cfg.Transport.CustomRelayURL = strings.TrimRight(relayURL, "/")
			cfg.Transport.RelayMode = "custom"
		}
		if saveDir != "" {
			cfg.Receive.DownloadDir = saveDir
		}
		if deviceName != "" {
			cfg.Device.Name = deviceName
		}
		return &cfg, false, nil
	}
	if !os.IsNotExist(err) {
		return nil, false, err
	}
	cfg, err := NewDefault(deviceName, relayURL, saveDir)
	if err != nil {
		return nil, false, err
	}
	if err := Save(cfgPath, cfg); err != nil {
		return nil, false, err
	}
	return cfg, true, nil
}

func Save(cfgPath string, cfg *Config) error {
	dir := filepath.Dir(cfgPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(cfgPath, append(raw, '\n'), 0o600)
}

func (c *Config) ActiveRelayURL() string {
	if c.Transport.RelayMode == "custom" && c.Transport.CustomRelayURL != "" {
		return strings.TrimRight(c.Transport.CustomRelayURL, "/")
	}
	return strings.TrimRight(c.Transport.DefaultRelayURL, "/")
}

func (c *Config) KeyBytes() ([]byte, error) {
	key, err := base64.RawURLEncoding.DecodeString(c.Pairing.Key)
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("invalid 256-bit room key")
	}
	return key, nil
}

// PairingURL returns the URL containing #<K>.<pwaAuthToken>. Callers must never log this value.
func (c *Config) PairingURL() string {
	return fmt.Sprintf("%s/r/%s#%s.%s", c.ActiveRelayURL(), c.Pairing.RoomID, c.Pairing.Key, c.Pairing.PWAAuthToken)
}

type DesktopInvite struct {
	Version      int    `json:"v"`
	RoomID       string `json:"roomId"`
	Key          string `json:"key"`
	PCAuthToken  string `json:"pcAuthToken"`
	PWAAuthToken string `json:"pwaAuthToken,omitempty"`
	RelayURL     string `json:"relayUrl"`
}

const desktopInvitePrefix = "clipdrop-pc://"

// DesktopInviteCode encodes room credentials for pairing a second desktop (Windows <-> Linux).
// Unlike PairingURL (for phones), this includes pcAuthToken and must never be shared publicly.
func (c *Config) DesktopInviteCode() (string, error) {
	inv := DesktopInvite{
		Version:      1,
		RoomID:       c.Pairing.RoomID,
		Key:          c.Pairing.Key,
		PCAuthToken:  c.Pairing.PCAuthToken,
		PWAAuthToken: c.Pairing.PWAAuthToken,
		RelayURL:     c.ActiveRelayURL(),
	}
	raw, err := json.Marshal(inv)
	if err != nil {
		return "", err
	}
	return desktopInvitePrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// ApplyDesktopInviteCode updates the config to join an existing desktop room.
func (c *Config) ApplyDesktopInviteCode(code string) error {
	trimmed := strings.TrimSpace(code)
	if !strings.HasPrefix(trimmed, desktopInvitePrefix) {
		return fmt.Errorf("邀请码格式无效，需以 %s 开头", desktopInvitePrefix)
	}
	payload := strings.TrimPrefix(trimmed, desktopInvitePrefix)
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return fmt.Errorf("邀请码解码失败: %w", err)
	}
	var inv DesktopInvite
	if err := json.Unmarshal(raw, &inv); err != nil {
		return fmt.Errorf("邀请码内容无效: %w", err)
	}
	if len(inv.RoomID) < 16 || len(inv.PCAuthToken) < 16 {
		return fmt.Errorf("邀请码缺少必要凭据")
	}
	keyBytes, err := base64.RawURLEncoding.DecodeString(inv.Key)
	if err != nil || len(keyBytes) != 32 {
		return fmt.Errorf("邀请码密钥长度无效")
	}
	c.Pairing.RoomID = inv.RoomID
	c.Pairing.Key = inv.Key
	c.Pairing.PCAuthToken = inv.PCAuthToken
	if len(inv.PWAAuthToken) >= 16 {
		c.Pairing.PWAAuthToken = inv.PWAAuthToken
	}
	if strings.HasPrefix(inv.RelayURL, "http://") || strings.HasPrefix(inv.RelayURL, "https://") {
		c.Transport.CustomRelayURL = strings.TrimRight(inv.RelayURL, "/")
		c.Transport.RelayMode = "custom"
	}
	return nil
}

// RotateRoom generates fresh roomId, key, and pcAuthToken for this desktop.
func (c *Config) RotateRoom() error {
	roomID, err := randomB64URL(16)
	if err != nil {
		return err
	}
	key, err := randomB64URL(32)
	if err != nil {
		return err
	}
	authToken, err := randomB64URL(32)
	if err != nil {
		return err
	}
	pwaToken, err := randomB64URL(32)
	if err != nil {
		return err
	}
	c.Pairing.RoomID = roomID
	c.Pairing.Key = key
	c.Pairing.PCAuthToken = authToken
	c.Pairing.PWAAuthToken = pwaToken
	return nil
}
