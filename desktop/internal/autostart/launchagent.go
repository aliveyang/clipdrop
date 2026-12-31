package autostart

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
)

const darwinLaunchAgentLabel = "com.clipdrop.desktop"

func xmlEscape(s string) (string, error) {
	var buf bytes.Buffer
	if err := xml.EscapeText(&buf, []byte(s)); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// validateDarwinAutostartPath prevents persisting ephemeral App Translocation or mounted DMG paths
// into a LaunchAgent plist that would silently break on the next reboot.
func validateDarwinAutostartPath(exePath string) error {
	if strings.Contains(exePath, "/AppTranslocation/") {
		return fmt.Errorf("当前应用处于 macOS 临时隔离路径，请先将 ClipDrop.app 拖入「应用程序」文件夹后再开启登录自启")
	}
	if strings.HasPrefix(exePath, "/Volumes/") {
		return fmt.Errorf("当前应用从磁盘映像运行，请先将 ClipDrop.app 拖入「应用程序」文件夹后再开启登录自启")
	}
	return nil
}

// isLaunchAgentDisabledInPrintOutput parses `launchctl print-disabled gui/<uid>` output
// to detect whether the user disabled the background item in macOS System Settings -> Login Items.
func isLaunchAgentDisabledInPrintOutput(output, label string) bool {
	needle := fmt.Sprintf(`"%s"`, label)
	for _, line := range strings.Split(output, "\n") {
		if !strings.Contains(line, needle) {
			continue
		}
		if strings.Contains(line, "=> disabled") || strings.Contains(line, "=> true") {
			return true
		}
	}
	return false
}

// buildLaunchAgentPlist generates a valid macOS LaunchAgent XML property list
// for launching ClipDrop silently into the menu bar at Aqua GUI login.
func buildLaunchAgentPlist(label, exePath string) ([]byte, error) {
	if strings.TrimSpace(label) == "" {
		return nil, fmt.Errorf("launch agent label is required")
	}
	if strings.TrimSpace(exePath) == "" {
		return nil, fmt.Errorf("executable path is required")
	}
	escLabel, err := xmlEscape(label)
	if err != nil {
		return nil, err
	}
	escExe, err := xmlEscape(exePath)
	if err != nil {
		return nil, err
	}
	content := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>--silent</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>LimitLoadToSessionType</key>
	<string>Aqua</string>
	<key>ProcessType</key>
	<string>Interactive</string>
	<key>EnvironmentVariables</key>
	<dict>
		<key>LC_CTYPE</key>
		<string>UTF-8</string>
	</dict>
</dict>
</plist>
`, escLabel, escExe)
	return []byte(content), nil
}
