//go:build windows

package service

import (
	"encoding/binary"
	"encoding/csv"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"github.com/kheesu/tether/server/internal/l10n"
)

func windowsTaskName(name string) string {
	return `\Tether\` + name
}

func currentWindowsUserID() string {
	if u, err := user.Current(); err == nil {
		if u.Uid != "" {
			return u.Uid
		}
		if u.Username != "" {
			return u.Username
		}
	}
	if name := os.Getenv("USERNAME"); name != "" {
		if dom := os.Getenv("USERDOMAIN"); dom != "" {
			return dom + `\` + name
		}
		return name
	}
	return ""
}

func windowsLogPath(home, name string) string {
	if name == "tether-hub" {
		return filepath.Join(home, ".tether", "hub", "hub.log")
	}
	return filepath.Join(home, ".tether", "node", "node.log")
}

func installPlatform(u Unit) error {
	task := windowsTaskName(u.Name)
	// schtasks reads task XML reliably only as UTF-16 with a byte order mark.
	xmlBody := utf16.Encode([]rune("\uFEFF<?xml version=\"1.0\" encoding=\"UTF-16\"?>\n" + renderWindowsTaskXML(u, currentWindowsUserID())))
	data := make([]byte, 0, 2*len(xmlBody))
	for _, c := range xmlBody {
		data = binary.LittleEndian.AppendUint16(data, c)
	}
	tmp, err := os.CreateTemp("", "tether-task-*.xml")
	if err != nil {
		return fmt.Errorf(l10n.T("Couldn't create the scheduled task: %w"), err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf(l10n.T("Couldn't create the scheduled task: %w"), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf(l10n.T("Couldn't create the scheduled task: %w"), err)
	}
	if out, err := exec.Command("schtasks", "/Create", "/TN", task, "/XML", tmpPath, "/F").CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf(l10n.T("Couldn't create the scheduled task: %s"), msg)
	}
	if out, err := exec.Command("schtasks", "/Run", "/TN", task).CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf(l10n.T("Couldn't start the scheduled task: %s"), msg)
	}
	return nil
}

func uninstallPlatform(name string) error {
	task := windowsTaskName(name)
	if err := exec.Command("schtasks", "/Query", "/TN", task).Run(); err != nil {
		return nil
	}
	_ = exec.Command("schtasks", "/End", "/TN", task).Run()
	if out, err := exec.Command("schtasks", "/Delete", "/TN", task, "/F").CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf(l10n.T("Couldn't delete the scheduled task: %s"), msg)
	}
	return nil
}

func restartPlatform(name string) error {
	task := windowsTaskName(name)
	_ = exec.Command("schtasks", "/End", "/TN", task).Run()
	if out, err := exec.Command("schtasks", "/Run", "/TN", task).CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf(l10n.T("Couldn't start the scheduled task: %s"), msg)
	}
	return nil
}

func queryPlatform(name string) (Status, error) {
	task := windowsTaskName(name)
	st := Status{Path: task, Linger: true}
	out, err := exec.Command("schtasks", "/Query", "/TN", task, "/FO", "CSV", "/NH").Output()
	if err != nil {
		return st, nil
	}
	st.Installed = true
	records, err := csv.NewReader(strings.NewReader(string(out))).ReadAll()
	if err == nil && len(records) > 0 && len(records[0]) >= 3 {
		status := strings.TrimSpace(records[0][2])
		st.Running = strings.EqualFold(status, "Running") || strings.Contains(status, l10n.T("Running"))
	}
	return st, nil
}

func logsPlatform(name string, lines int, follow bool) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return tailFile(os.Stdout, windowsLogPath(home, name), lines, follow)
}
