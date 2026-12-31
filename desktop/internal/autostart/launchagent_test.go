package autostart

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestBuildLaunchAgentPlist(t *testing.T) {
	exe := `/Applications/ClipDrop & "Test" <1>.app/Contents/MacOS/ClipDrop`
	raw, err := buildLaunchAgentPlist(darwinLaunchAgentLabel, exe)
	if err != nil {
		t.Fatalf("buildLaunchAgentPlist failed: %v", err)
	}
	s := string(raw)
	if !strings.Contains(s, "<string>com.clipdrop.desktop</string>") {
		t.Fatalf("missing label in plist:\n%s", s)
	}
	if !strings.Contains(s, "<string>--silent</string>") {
		t.Fatalf("missing --silent flag in plist:\n%s", s)
	}
	if !strings.Contains(s, "<string>Aqua</string>") {
		t.Fatalf("missing Aqua session type in plist:\n%s", s)
	}
	if !strings.Contains(s, "<key>LC_CTYPE</key>") {
		t.Fatalf("missing LC_CTYPE UTF-8 env in plist:\n%s", s)
	}
	if !strings.Contains(s, "&amp;") || !strings.Contains(s, "&lt;1&gt;") {
		t.Fatalf("special XML chars not escaped:\n%s", s)
	}

	// Verify well-formed XML
	dec := xml.NewDecoder(strings.NewReader(s))
	for {
		_, err := dec.Token()
		if err != nil {
			if err.Error() == "EOF" {
				break
			}
			t.Fatalf("generated plist is not well-formed XML: %v\n%s", err, s)
		}
	}
}

func TestValidateDarwinAutostartPath(t *testing.T) {
	if err := validateDarwinAutostartPath("/Applications/ClipDrop.app/Contents/MacOS/ClipDrop"); err != nil {
		t.Fatalf("expected /Applications path to be valid, got %v", err)
	}
	if err := validateDarwinAutostartPath("/private/var/folders/xx/T/AppTranslocation/ABC/d/ClipDrop.app/Contents/MacOS/ClipDrop"); err == nil {
		t.Fatalf("expected AppTranslocation path to be rejected")
	}
	if err := validateDarwinAutostartPath("/Volumes/ClipDrop/ClipDrop.app/Contents/MacOS/ClipDrop"); err == nil {
		t.Fatalf("expected mounted DMG /Volumes path to be rejected")
	}
}

func TestIsLaunchAgentDisabledInPrintOutput(t *testing.T) {
	sample := `disabled services = {
	"com.clipdrop.desktop" => disabled
	"com.example.other" => enabled
}`
	if !isLaunchAgentDisabledInPrintOutput(sample, "com.clipdrop.desktop") {
		t.Fatalf("expected disabled label to be detected")
	}
	if isLaunchAgentDisabledInPrintOutput(sample, "com.example.other") {
		t.Fatalf("expected enabled label not to be flagged disabled")
	}
}
