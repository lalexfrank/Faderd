// Package launch opens the settings UI in a browser window.
package launch

import (
	"os/exec"
	"strings"
	"syscall"
)

// appBrowsers support --app=URL for a chromeless window, in preference order.
var appBrowsers = []string{"brave", "brave-browser", "google-chrome-stable", "google-chrome", "chromium", "chromium-browser"}

// Command returns the argv that would open url.
func Command(url, browser string) []string {
	var argv []string
	if browser = strings.TrimSpace(browser); browser != "" {
		if strings.Contains(browser, "{url}") {
			argv = strings.Fields(strings.ReplaceAll(browser, "{url}", url))
		} else {
			argv = append(strings.Fields(browser), url)
		}
	} else {
		for _, b := range appBrowsers {
			if p, err := exec.LookPath(b); err == nil {
				argv = []string{p, "--app=" + url}
				break
			}
		}
		if argv == nil {
			argv = []string{"xdg-open", url}
		}
	}
	// Run it as its own transient unit so the browser isn't part of
	// faderd.service's cgroup (stopping faderd would otherwise kill it).
	if p, err := exec.LookPath("systemd-run"); err == nil {
		argv = append([]string{p, "--user", "--quiet", "--collect", "--"}, argv...)
	}
	return argv
}

// Open opens url without waiting for the browser.
func Open(url, browser string) error {
	argv := Command(url, browser)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}
