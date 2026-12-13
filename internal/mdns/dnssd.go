package mdns

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// dnssdPath is a variable so tests can substitute a fake dns-sd.
var dnssdPath = "/usr/bin/dns-sd"

// watchdog runs dns-sd and kills it as soon as its stdin closes. air-hole
// holds the write end, so the registration is withdrawn even if air-hole
// crashes or is killed, and no stale printer is left on the network.
const watchdog = `"$0" "$@" & pid=$!
trap 'kill $pid 2>/dev/null; exit 0' TERM INT HUP
read _ignored
kill $pid 2>/dev/null
wait $pid 2>/dev/null
exit 0`

// dnssd registers through the system mDNSResponder by running
// `dns-sd -R` (macOS ships it at /usr/bin/dns-sd).
type dnssd struct {
	mu    sync.Mutex
	cmd   *exec.Cmd
	stdin io.WriteCloser
	done  chan struct{}
}

func newDNSSD() (*dnssd, error) {
	if _, err := os.Stat(dnssdPath); err != nil {
		return nil, fmt.Errorf("%s not found: %w", dnssdPath, errUnavailable)
	}
	return &dnssd{}, nil
}

func (d *dnssd) Backend() string { return "mDNSResponder (dns-sd)" }

func (d *dnssd) Hostname() string {
	if out, err := exec.Command("/usr/sbin/scutil", "--get", "LocalHostName").Output(); err == nil {
		if h := strings.TrimSpace(string(out)); h != "" {
			return h + ".local"
		}
	}
	h, _ := os.Hostname()
	h, _, _ = strings.Cut(h, ".")
	return h + ".local"
}

func (d *dnssd) Register(ctx context.Context, s Service) (string, error) {
	if s.Interface != "" {
		// dns-sd -R has no interface option; the HTTP listener is still
		// restricted to the interface.
		fmt.Fprintf(os.Stderr, "note: dns-sd advertises on all interfaces; only the IPP listener is limited to %s\n", s.Interface)
	}
	args := []string{"-c", watchdog, dnssdPath, "-R", s.Name, ServiceType + "," + Subtype, "local", strconv.Itoa(s.Port)}
	args = append(args, s.TXT...)
	cmd := exec.Command("/bin/sh", args...)
	// Own process group: a Ctrl+C in the terminal reaches only air-hole,
	// which then withdraws the service in order.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start dns-sd: %w", err)
	}
	d.mu.Lock()
	d.cmd, d.stdin, d.done = cmd, stdin, make(chan struct{})
	d.mu.Unlock()

	registered := make(chan string, 1)
	failed := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			if name, ok := parseRegistered(line); ok {
				select {
				case registered <- name:
				default:
				}
			} else if strings.Contains(line, "error") || strings.Contains(line, "Error") {
				select {
				case failed <- line:
				default:
				}
			}
		}
	}()
	go func() {
		cmd.Wait()
		close(d.done)
	}()

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case name := <-registered:
		return name, nil
	case line := <-failed:
		d.Close()
		return "", fmt.Errorf("dns-sd: %s", strings.TrimSpace(line))
	case <-d.done:
		return "", errors.New("dns-sd exited before the service was registered")
	case <-timer.C:
		// dns-sd may buffer its output when it isn't on a terminal; it's
		// still running, so the registration is in place.
		return s.Name, nil
	case <-ctx.Done():
		d.Close()
		return "", ctx.Err()
	}
}

// parseRegistered extracts the instance name from a dns-sd line such as
// "20:38:12.123  Got a reply for service air-hole @ mbp._ipp._tcp.local.: Name now registered and active".
func parseRegistered(line string) (string, bool) {
	const marker = "Name now registered and active"
	if !strings.Contains(line, marker) {
		return "", false
	}
	_, rest, ok := strings.Cut(line, "service ")
	if !ok {
		return "", true
	}
	name, _, ok := strings.Cut(rest, "."+ServiceType)
	if !ok {
		return "", true
	}
	return unescapeDNS(name), true
}

// unescapeDNS turns DNS escapes such as \032 and \. back into characters.
func unescapeDNS(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isDigits(s[i+1:i+4]) {
			n, _ := strconv.Atoi(s[i+1 : i+4])
			b.WriteByte(byte(n))
			i += 3
			continue
		}
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (d *dnssd) Close() error {
	d.mu.Lock()
	cmd, stdin, done := d.cmd, d.stdin, d.done
	d.cmd = nil
	d.mu.Unlock()
	if cmd == nil {
		return nil
	}
	stdin.Close() // the watchdog kills dns-sd
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
	return nil
}
