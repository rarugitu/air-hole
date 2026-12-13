// Package mdns advertises the printer with DNS-SD over multicast DNS
// (PRD §6.1). Backends: the system mDNSResponder through dns-sd (macOS),
// Avahi over D-Bus (Linux), an embedded responder ("builtin", Linux without
// Avahi), and "none" for tests.
package mdns

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
)

// ServiceType is the DNS-SD service type, and Subtype the AirPrint subtype
// iOS browses for.
const (
	ServiceType = "_ipp._tcp"
	Subtype     = "_universal"
)

// Service is what gets registered.
type Service struct {
	Name      string   // instance name, e.g. "air-hole @ mbp"
	Port      int      // TCP port of the IPP server
	TXT       []string // key=value pairs
	Interface string   // network interface name; "" means all
}

// Advertiser registers one service until Close.
type Advertiser interface {
	// Backend describes the mechanism for the banner, e.g. "mDNSResponder".
	Backend() string
	// Hostname is the .local host name clients resolve, e.g. "mbp.local".
	Hostname() string
	// Register publishes the service and returns the registered instance
	// name, which differs from s.Name when the backend resolved a conflict.
	Register(ctx context.Context, s Service) (string, error)
	// Close withdraws the service (F-D3).
	Close() error
}

// Backends accepted by --mdns.
var Backends = []string{"auto", "dns-sd", "avahi", "builtin", "none"}

// New returns the advertiser for a --mdns value (F-D5).
func New(backend string) (Advertiser, error) {
	switch backend {
	case "auto":
		switch runtime.GOOS {
		case "darwin":
			return newDNSSD()
		case "linux":
			a, err := newAvahi()
			if err == nil {
				return a, nil
			}
			b, berr := newBuiltin()
			if berr != nil {
				return nil, fmt.Errorf("no mDNS backend available: %w; %w\n"+
					"  Start avahi-daemon (e.g. `sudo systemctl start avahi-daemon`)", err, berr)
			}
			return b, nil
		}
		return nil, fmt.Errorf("no mDNS backend for %s", runtime.GOOS)
	case "dns-sd":
		return newDNSSD()
	case "avahi":
		return newAvahi()
	case "builtin":
		return newBuiltin()
	case "none":
		return none{}, nil
	}
	return nil, fmt.Errorf("unknown mDNS backend %q (want one of %s)", backend, strings.Join(Backends, ", "))
}

// none advertises nothing. Clients must be given the ipp:// URL by hand.
type none struct{}

func (none) Backend() string { return "none (not advertised)" }
func (none) Hostname() string {
	h, _ := os.Hostname()
	return h
}
func (none) Register(_ context.Context, s Service) (string, error) { return s.Name, nil }
func (none) Close() error                                          { return nil }

var errUnavailable = errors.New("backend unavailable")
