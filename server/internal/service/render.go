package service

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"path/filepath"
	"strings"
)

func unitDescription(name string) string {
	switch name {
	case "tether-hub":
		return "Tether Hub (tether-hub)"
	case "tether-node":
		return "Tether Node (tether-node)"
	default:
		return fmt.Sprintf("Tether (%s)", name)
	}
}

// renderSystemdUnit generates a systemd user unit file for u.
func renderSystemdUnit(u Unit) string {
	parts := make([]string, 0, 1+len(u.Args))
	parts = append(parts, quoteSystemdArg(u.Exe))
	for _, a := range u.Args {
		parts = append(parts, quoteSystemdArg(a))
	}
	return fmt.Sprintf(`[Unit]
Description=%s
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
`, unitDescription(u.Name), strings.Join(parts, " "))
}

// quoteSystemdArg escapes systemd specifiers (%) and quotes arguments that
// contain whitespace, quotes, or backslashes.
func quoteSystemdArg(s string) string {
	s = strings.ReplaceAll(s, "%", "%%")
	if s == "" || strings.ContainsAny(s, " \t\n\r\"'\\") {
		var b strings.Builder
		b.WriteByte('"')
		for i := 0; i < len(s); i++ {
			if s[i] == '\\' || s[i] == '"' {
				b.WriteByte('\\')
			}
			b.WriteByte(s[i])
		}
		b.WriteByte('"')
		return b.String()
	}
	return s
}

func launchdLabel(name string) string {
	return "io.github.kheesu." + name
}

func launchdPlistPath(home, name string) string {
	return filepath.Join(home, "Library", "LaunchAgents", launchdLabel(name)+".plist")
}

func launchdLogPath(home, name string) string {
	return filepath.Join(home, "Library", "Logs", "Tether", name+".log")
}

// renderLaunchdPlist generates a macOS LaunchAgent plist for u.
func renderLaunchdPlist(u Unit, logPath string) string {
	var argsBuf strings.Builder
	writeString := func(val string) {
		argsBuf.WriteString("    <string>")
		argsBuf.WriteString(xmlEscape(val))
		argsBuf.WriteString("</string>\n")
	}
	writeString(u.Exe)
	for _, a := range u.Args {
		writeString(a)
	}
	escapedLog := xmlEscape(logPath)
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>

  <key>ProgramArguments</key>
  <array>
%s  </array>

  <key>RunAtLoad</key>
  <true/>

  <key>KeepAlive</key>
  <true/>

  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, xmlEscape(launchdLabel(u.Name)), argsBuf.String(), escapedLog, escapedLog)
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func quoteWindowsArg(s string) string {
	if s == "" || strings.ContainsAny(s, " \t\"") {
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return s
}

func joinWindowsArgs(args []string) string {
	parts := make([]string, 0, len(args))
	for _, a := range args {
		parts = append(parts, quoteWindowsArg(a))
	}
	return strings.Join(parts, " ")
}

// renderWindowsTaskXML generates a Windows Task Scheduler 1.2 XML definition
// for u. Using XML instead of plain schtasks /Create flags lets us disable
// Windows's battery and 72-hour execution limits and configure automatic
// restart on failure without requiring Administrator privileges. It has no XML
// declaration: the caller writes one matching the file's encoding.
func renderWindowsTaskXML(u Unit, userID string) string {
	var triggerUser, principalUser string
	if userID != "" {
		escapedUser := xmlEscape(userID)
		triggerUser = fmt.Sprintf("\n      <UserId>%s</UserId>", escapedUser)
		principalUser = fmt.Sprintf("\n      <UserId>%s</UserId>", escapedUser)
	}
	var argsElem string
	if len(u.Args) > 0 {
		argsElem = fmt.Sprintf("\n      <Arguments>%s</Arguments>", xmlEscape(joinWindowsArgs(u.Args)))
	}
	return fmt.Sprintf(`<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>%s</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>%s
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">%s
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>999</Count>
    </RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>%s</Command>%s
    </Exec>
  </Actions>
</Task>
`, xmlEscape(unitDescription(u.Name)), triggerUser, principalUser, xmlEscape(u.Exe), argsElem)
}

func formatCommand(exe string, args []string) string {
	parts := make([]string, 0, 1+len(args))
	parts = append(parts, quoteShell(exe))
	for _, a := range args {
		parts = append(parts, quoteShell(a))
	}
	return strings.Join(parts, " ")
}

func quoteShell(s string) string {
	if s == "" || strings.ContainsAny(s, " \t\n'\"\\$`!&|;<>()[]*?~") {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}
