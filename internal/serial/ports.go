package serial

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Port is a serial device the user could pick.
type Port struct {
	Path   string `json:"path"`   // what goes in the config: a stable name when there is one
	Device string `json:"device"` // the tty it points at right now
	Name   string `json:"name"`   // human-readable label
}

// ListPorts finds USB serial devices under root (normally "/"). It prefers
// /dev/deej (a user udev rule) and the stable /dev/serial/by-id names udev
// creates by default, then lists any remaining ttyUSB/ttyACM devices.
// Nothing is opened, so listing can't disturb other serial hardware.
func ListPorts(root string) []Port {
	var out []Port
	seen := map[string]bool{}

	deej := filepath.Join(root, "dev/deej")
	if dev, err := filepath.EvalSymlinks(deej); err == nil {
		out = append(out, Port{Path: deej, Device: dev, Name: "deej (your udev rule)"})
		seen[dev] = true
	}

	byID := filepath.Join(root, "dev/serial/by-id")
	entries, _ := os.ReadDir(byID)
	var ids []Port
	for _, e := range entries {
		p := filepath.Join(byID, e.Name())
		dev, err := filepath.EvalSymlinks(p)
		if err != nil || seen[dev] {
			continue
		}
		seen[dev] = true
		ids = append(ids, Port{Path: p, Device: dev, Name: prettyByID(e.Name())})
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].Name < ids[j].Name })
	out = append(out, ids...)

	var raw []Port
	for _, pattern := range []string{"dev/ttyUSB*", "dev/ttyACM*"} {
		matches, _ := filepath.Glob(filepath.Join(root, pattern))
		for _, m := range matches {
			if !seen[m] {
				seen[m] = true
				raw = append(raw, Port{Path: m, Device: m, Name: filepath.Base(m)})
			}
		}
	}
	sort.Slice(raw, func(i, j int) bool { return raw[i].Path < raw[j].Path })
	return append(out, raw...)
}

// prettyByID turns "usb-1a86_USB2.0-Serial-if00-port0" into "1a86 USB2.0-Serial".
func prettyByID(name string) string {
	name = strings.TrimPrefix(name, "usb-")
	if i := strings.LastIndex(name, "-if"); i > 0 {
		name = name[:i]
	}
	return strings.ReplaceAll(name, "_", " ")
}
