// Package tray shows faderd in the system tray (StatusNotifierItem over D-Bus,
// pure Go). Clicking the icon opens the settings UI.
package tray

import (
	_ "embed"
	"time"

	"fyne.io/systray"
)

//go:embed icon.png
var icon []byte

// Run shows the tray icon and blocks until Quit is called.
func Run(open func(), quit func(), tooltip func() string) {
	systray.Run(func() {
		systray.SetIcon(icon)
		systray.SetTitle("faderd")
		systray.SetTooltip("faderd")
		systray.SetOnTapped(open)

		openItem := systray.AddMenuItem("Open settings", "Assign apps to sliders")
		systray.AddSeparator()
		quitItem := systray.AddMenuItem("Quit", "Stop faderd")

		go func() {
			for {
				select {
				case <-openItem.ClickedCh:
					open()
				case <-quitItem.ClickedCh:
					quit()
					return
				}
			}
		}()
		go func() {
			last := ""
			for range time.Tick(2 * time.Second) {
				if t := tooltip(); t != last {
					systray.SetTooltip(t)
					last = t
				}
			}
		}()
	}, func() {})
}

// Quit removes the tray icon and makes Run return.
func Quit() { systray.Quit() }
