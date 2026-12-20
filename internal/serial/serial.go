// Package serial reads slider positions from a deej-compatible Arduino.
//
// The board prints one line per update, values separated by "|", e.g.
// "1023|512|0|77|900". The port is opened with raw termios in pure Go, and the
// reader reconnects on its own when the device disappears or goes quiet.
package serial

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// StallTimeout is how long the port may go without a complete line before
// it's closed and reopened.
const StallTimeout = 3 * time.Second

// Status describes the connection for the UI.
type Status struct {
	Connected bool   `json:"connected"`
	Port      string `json:"port"`
	Error     string `json:"error,omitempty"`
	Sliders   int    `json:"sliders"`
}

// Reader owns the serial connection.
type Reader struct {
	mu       sync.Mutex
	port     string
	baud     int
	adcMax   int
	status   Status
	out      chan []float64
	reconfig chan struct{}
}

// New returns a Reader; call Configure then Run.
func New() *Reader {
	return &Reader{
		out:      make(chan []float64, 1),
		reconfig: make(chan struct{}, 1),
		baud:     9600,
		adcMax:   1023,
	}
}

// Configure sets the port settings, reconnecting if they changed.
func (r *Reader) Configure(port string, baud, adcMax int) {
	r.mu.Lock()
	changed := port != r.port || baud != r.baud || adcMax != r.adcMax
	r.port, r.baud, r.adcMax = port, baud, adcMax
	r.mu.Unlock()
	if changed {
		select {
		case r.reconfig <- struct{}{}:
		default:
		}
	}
}

// Values delivers the latest normalized (0..1) slider positions. Old values are
// dropped if the consumer falls behind; only the newest matters.
func (r *Reader) Values() <-chan []float64 { return r.out }

// Status returns the current connection status.
func (r *Reader) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (r *Reader) settings() (string, int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.port, r.baud, r.adcMax
}

func (r *Reader) setStatus(s Status) {
	r.mu.Lock()
	r.status = s
	r.mu.Unlock()
}

// Run connects and reads until ctx is cancelled.
func (r *Reader) Run(ctx context.Context) {
	for ctx.Err() == nil {
		// settings are read fresh below, so a pending "changed" signal is moot
		select {
		case <-r.reconfig:
		default:
		}
		port, baud, adcMax := r.settings()
		f, err := Open(port, baud)
		if err != nil {
			r.setStatus(Status{Port: port, Error: friendly(port, err)})
			r.wait(ctx, 2*time.Second)
			continue
		}
		r.setStatus(Status{Port: port, Error: "opened, waiting for data"})
		err = r.readLoop(ctx, f, port, adcMax)
		closePort(f)
		if ctx.Err() != nil {
			return
		}
		msg := "disconnected"
		if err != nil {
			msg = err.Error()
		}
		r.setStatus(Status{Port: port, Error: msg})
		r.wait(ctx, 500*time.Millisecond)
	}
}

func (r *Reader) wait(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-r.reconfig:
	case <-t.C:
	}
}

var errReconfigured = errors.New("settings changed, reconnecting")

func (r *Reader) readLoop(ctx context.Context, f *os.File, port string, adcMax int) error {
	done := make(chan struct{})
	defer close(done)
	reconfigured := false
	var mu sync.Mutex
	go func() {
		select {
		case <-ctx.Done():
		case <-r.reconfig:
			mu.Lock()
			reconfigured = true
			mu.Unlock()
		case <-done:
			return
		}
		closePort(f) // unblocks the pending read
	}()

	br := bufio.NewReaderSize(f, 512)
	connected := false
	for {
		_ = f.SetReadDeadline(time.Now().Add(StallTimeout))
		line, err := br.ReadString('\n')
		if err != nil {
			mu.Lock()
			rc := reconfigured
			mu.Unlock()
			switch {
			case rc:
				return errReconfigured
			case errors.Is(err, os.ErrDeadlineExceeded):
				return fmt.Errorf("no data for %s, reconnecting", StallTimeout)
			default:
				return err
			}
		}
		vals, ok := ParseLine(line, adcMax)
		if !ok {
			continue
		}
		if !connected {
			connected = true
			r.setStatus(Status{Connected: true, Port: port, Sliders: len(vals)})
		} else if r.Status().Sliders != len(vals) {
			r.setStatus(Status{Connected: true, Port: port, Sliders: len(vals)})
		}
		r.publish(vals)
	}
}

func (r *Reader) publish(vals []float64) {
	select {
	case r.out <- vals:
		return
	default:
	}
	select {
	case <-r.out:
	default:
	}
	select {
	case r.out <- vals:
	default:
	}
}

// ParseLine turns "1023|512|0" into normalized values. Malformed lines (common
// right after the port opens) return ok=false.
func ParseLine(line string, adcMax int) ([]float64, bool) {
	line = strings.TrimSpace(line)
	if line == "" || adcMax <= 0 {
		return nil, false
	}
	parts := strings.Split(line, "|")
	if len(parts) > 32 {
		return nil, false
	}
	out := make([]float64, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return nil, false
		}
		if n < 0 {
			n = 0
		}
		if n > adcMax {
			n = adcMax
		}
		out[i] = float64(n) / float64(adcMax)
	}
	return out, true
}

var speeds = map[int]uint32{
	9600:   unix.B9600,
	19200:  unix.B19200,
	38400:  unix.B38400,
	57600:  unix.B57600,
	115200: unix.B115200,
	230400: unix.B230400,
}

// Open opens a serial device in raw 8N1 mode. The returned file supports read
// deadlines.
func Open(path string, baud int) (*os.File, error) {
	speed, ok := speeds[baud]
	if !ok {
		return nil, fmt.Errorf("unsupported baud rate %d", baud)
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	t, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("%s doesn't look like a serial port: %w", path, err)
	}
	t.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON | unix.IXOFF | unix.IXANY
	t.Oflag &^= unix.OPOST
	t.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	t.Cflag &^= unix.CSIZE | unix.PARENB | unix.CSTOPB | unix.CRTSCTS | unix.CBAUD
	t.Cflag |= unix.CS8 | unix.CREAD | unix.CLOCAL | speed
	t.Ispeed, t.Ospeed = speed, speed
	t.Cc[unix.VMIN] = 1
	t.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, t); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("configure %s: %w", path, err)
	}
	// Exclusive mode: a second opener (e.g. a leftover deej) gets EBUSY instead
	// of silently stealing half the lines.
	_ = unix.IoctlSetInt(fd, unix.TIOCEXCL, 0)
	return os.NewFile(uintptr(fd), path), nil
}

// closePort drops exclusive mode before closing, so the next open (ours after
// a stall, or another program) isn't refused while something else still holds
// the tty open.
func closePort(f *os.File) {
	if rc, err := f.SyscallConn(); err == nil {
		_ = rc.Control(func(fd uintptr) { _ = unix.IoctlSetInt(int(fd), unix.TIOCNXCL, 0) })
	}
	f.Close()
}

func friendly(port string, err error) string {
	switch {
	case errors.Is(err, unix.ENOENT):
		return fmt.Sprintf("%s not found; is the mixer plugged in?", port)
	case errors.Is(err, unix.EACCES):
		return fmt.Sprintf("no permission to open %s; add your user to the group that owns it (uucp on Arch, dialout on Debian/Ubuntu/Fedora)", port)
	case errors.Is(err, unix.EBUSY):
		return fmt.Sprintf("%s is busy; is deej or a serial monitor still running?", port)
	}
	return err.Error()
}
