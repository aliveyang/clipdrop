package webui

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// startDetached launches a GUI helper process and reaps it asynchronously so no zombie processes accumulate.
func startDetached(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}

// OpenAppWindow prefers launching a frameless Chromium/Edge --app window for native-like UX,
// falling back to the OS default browser if no Chromium-based browser is found.
func OpenAppWindow(targetURL string) error {
	if browser := findChromiumBrowser(); browser != "" {
		profileBase, _ := os.UserConfigDir()
		args := buildChromiumAppArgs(runtime.GOOS, targetURL, profileBase)
		if err := startDetached(exec.Command(browser, args...)); err == nil {
			return nil
		}
	}
	return openDefaultBrowser(targetURL)
}

func buildChromiumAppArgs(goos, targetURL, profileBaseDir string) []string {
	args := []string{"--app=" + targetURL, "--window-size=460,720"}
	if goos == "darwin" {
		args = append(args,
			"--no-first-run",
			"--no-default-browser-check",
			"--disable-default-apps",
		)
		if profileBaseDir != "" {
			profileDir := filepath.Join(profileBaseDir, "clipdrop", "webui-profile")
			_ = os.MkdirAll(profileDir, 0o700)
			args = append(args, "--user-data-dir="+profileDir)
		}
	}
	return args
}

func darwinChromiumCandidates(homeDir string) []string {
	rels := []string{
		"Google Chrome.app/Contents/MacOS/Google Chrome",
		"Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		"Brave Browser.app/Contents/MacOS/Brave Browser",
		"Chromium.app/Contents/MacOS/Chromium",
	}
	out := make([]string, 0, len(rels)*2)
	for _, r := range rels {
		out = append(out, filepath.Join("/Applications", r))
	}
	if homeDir != "" {
		for _, r := range rels {
			out = append(out, filepath.Join(homeDir, "Applications", r))
		}
	}
	return out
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
	case "darwin":
		home, _ := os.UserHomeDir()
		for _, p := range darwinChromiumCandidates(home) {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}

func openDefaultBrowser(targetURL string) error {
	switch runtime.GOOS {
	case "windows":
		return startDetached(exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL))
	case "linux":
		return startDetached(exec.Command("xdg-open", targetURL))
	case "darwin":
		return startDetached(exec.Command("open", targetURL))
	default:
		return nil
	}
}

// OpenDirectory opens the download folder in the OS file manager.
func OpenDirectory(dir string) error {
	_ = os.MkdirAll(dir, 0o755)
	switch runtime.GOOS {
	case "windows":
		return startDetached(exec.Command("explorer.exe", dir))
	case "linux":
		return startDetached(exec.Command("xdg-open", dir))
	case "darwin":
		return startDetached(exec.Command("open", dir))
	default:
		return nil
	}
}
