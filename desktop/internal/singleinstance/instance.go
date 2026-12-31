package singleinstance

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

type Lock interface {
	SaveWakeURL(wakeURL string)
	Release()
}

type stateFile struct {
	PID     int    `json:"pid"`
	WakeURL string `json:"wakeUrl"`
}

func stateFilePath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "clipdrop-instance.json")
	}
	return filepath.Join(dir, "clipdrop", "instance.json")
}

func writeStateFile(wakeURL string) {
	p := stateFilePath()
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	raw, _ := json.Marshal(stateFile{PID: os.Getpid(), WakeURL: wakeURL})
	_ = os.WriteFile(p, raw, 0o600)
}

func removeStateFile() {
	_ = os.Remove(stateFilePath())
}

// TryWakeExisting sends a local wake request to an already running ClipDrop instance.
func TryWakeExisting() bool {
	raw, err := os.ReadFile(stateFilePath())
	if err != nil {
		return false
	}
	var st stateFile
	if err := json.Unmarshal(raw, &st); err != nil || st.WakeURL == "" {
		return false
	}
	cli := &http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := cli.Post(st.WakeURL, "application/json", nil)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}
