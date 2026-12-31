package webui

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// OpenAppWindow prefers launching a frameless Chromium/Edge --app window for native-like UX,
// falling back to the OS default browser if no Chromium-based browser is found.
func OpenAppWindow(targetURL string) error {
	if browser := findChromiumBrowser(); browser != "" {
		cmd := exec.Command(browser, "--app="+targetURL, "--window-size=460,720")
		if err := cmd.Start(); err == nil {
			return nil
		}
	}
	return openDefaultBrowser(targetURL)
}

func findChromiumBrowser() string {
	switch runtime.GOOS {
	case "windows":
		candidates := []string{
			filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(os.Getenv("ProgramFiles"), "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("ProgramFiles(x86)"), "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("LocalAppData"), "Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join(os.Getenv("ProgramFiles"), "BraveSoftware", "Brave-Browser", "Application", "brave.exe"),
		}
		for _, p := range candidates {
			if p != "" {
				if _, err := os.Stat(p); err == nil {
					return p
				}
			}
		}
		for _, name := range []string{"msedge", "chrome", "brave"} {
			if p, err := exec.LookPath(name); err == nil {
				return p
			}
		}
	case "linux":
		for _, name := range []string{"google-chrome", "chromium", "chromium-browser", "microsoft-edge", "brave-browser"} {
			if p, err := exec.LookPath(name); err == nil {
				return p
			}
		}
	}
	return ""
}

func openDefaultBrowser(targetURL string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL).Start()
	case "linux":
		return exec.Command("xdg-open", targetURL).Start()
	case "darwin":
		return exec.Command("open", targetURL).Start()
	default:
		return nil
	}
}

// OpenDirectory opens the download folder in the OS file manager.
func OpenDirectory(dir string) error {
	_ = os.MkdirAll(dir, 0o755)
	switch runtime.GOOS {
	case "windows":
		return exec.Command("explorer.exe", dir).Start()
	case "linux":
		return exec.Command("xdg-open", dir).Start()
	case "darwin":
		return exec.Command("open", dir).Start()
	default:
		return nil
	}
}
