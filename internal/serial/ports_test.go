package serial

import (
	"os"
	"path/filepath"
	"testing"
)

func TestListPorts(t *testing.T) {
	root := t.TempDir()
	dev := filepath.Join(root, "dev")
	os.MkdirAll(filepath.Join(dev, "serial/by-id"), 0o755)
	for _, n := range []string{"ttyUSB0", "ttyUSB1", "ttyACM0"} {
		os.WriteFile(filepath.Join(dev, n), nil, 0o644)
	}
	os.Symlink("../../ttyUSB0", filepath.Join(dev, "serial/by-id/usb-1a86_USB2.0-Serial-if00-port0"))
	os.Symlink("../../ttyACM0", filepath.Join(dev, "serial/by-id/usb-RAKwireless_WisCore_RAK4631_Board_ABC123-if00"))

	ports := ListPorts(root)
	var names []string
	for _, p := range ports {
		names = append(names, p.Name+"="+filepath.Base(p.Device))
	}
	want := []string{"1a86 USB2.0-Serial=ttyUSB0", "RAKwireless WisCore RAK4631 Board ABC123=ttyACM0", "ttyUSB1=ttyUSB1"}
	if len(names) != len(want) {
		t.Fatalf("got %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("got %v, want %v", names, want)
		}
	}
	if filepath.Base(filepath.Dir(ports[0].Path)) != "by-id" {
		t.Errorf("by-id ports should use the stable path, got %s", ports[0].Path)
	}

	// a udev /dev/deej rule comes first and hides the by-id alias of the same tty
	os.Symlink("ttyUSB0", filepath.Join(dev, "deej"))
	ports = ListPorts(root)
	if ports[0].Path != filepath.Join(dev, "deej") || len(ports) != 3 {
		t.Fatalf("with /dev/deej: %+v", ports)
	}
}
