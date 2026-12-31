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

type Config struct {
	Version   int       `json:"version"`
	Device    Device    `json:"device"`
	Pairing   Pairing   `json:"pairing"`
	Transport Transport `json:"transport"`
	Receive   Receive   `json:"receive"`
	Cache     Cache     `json:"cache"`
	Startup   Startup   `json:"startup"`
	Update    Update    `json:"update"`
}

type Device struct {
	DeviceID string `json:"deviceId"`
	Name     string `json:"name"`
}

type Pairing struct {
	RoomID      string `json:"roomId"`
	Key         string `json:"key"`
	PCAuthToken string `json:"pcAuthToken"`
}

type Transport struct {
	Mode            string `json:"mode"`
	RelayMode       string `json:"relayMode"`
	DefaultRelayURL string `json:"defaultRelayUrl"`
	CustomRelayURL  string `json:"customRelayUrl"`
}

type Receive struct {
	TextAction      string `json:"textAction"`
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
		relayURL = "http://127.0.0.1:8787"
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
	devID, err := randomB64URL(12)
	if err != nil {
		return nil, err
	}
	return &Config{
		Version: 1,
		Device:  Device{DeviceID: "dev-" + devID, Name: deviceName},
		Pairing: Pairing{RoomID: roomID, Key: key, PCAuthToken: authToken},
		Transport: Transport{
			Mode:            "relay_only",
			RelayMode:       "default",
			DefaultRelayURL: strings.TrimRight(relayURL, "/"),
		},
		Receive: Receive{
			TextAction:      "clipboard_only",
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

// PairingURL returns the URL containing #<K>. Callers must never log this value.
func (c *Config) PairingURL() string {
	return fmt.Sprintf("%s/r/%s#%s", c.ActiveRelayURL(), c.Pairing.RoomID, c.Pairing.Key)
}
