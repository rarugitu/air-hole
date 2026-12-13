package mdns

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	avahiService    = "org.freedesktop.Avahi"
	avahiServer     = avahiService + ".Server"
	avahiEntryGroup = avahiService + ".EntryGroup"

	avahiIfaceUnspec = int32(-1)
	avahiProtoUnspec = int32(-1)

	// EntryGroup states.
	groupEstablished = 2
	groupCollision   = 3
	groupFailure     = 4
)

// avahi registers through avahi-daemon over the D-Bus system bus.
type avahi struct {
	conn     *dbus.Conn
	server   dbus.BusObject
	hostname string

	mu    sync.Mutex
	group dbus.BusObject
}

func newAvahi() (*avahi, error) {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, fmt.Errorf("avahi: D-Bus system bus: %w", err)
	}
	var has bool
	if err := conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, avahiService).Store(&has); err != nil || !has {
		conn.Close()
		return nil, fmt.Errorf("avahi-daemon is not running: %w", errUnavailable)
	}
	a := &avahi{conn: conn, server: conn.Object(avahiService, "/")}
	if err := a.server.Call(avahiServer+".GetHostNameFqdn", 0).Store(&a.hostname); err != nil {
		conn.Close()
		return nil, fmt.Errorf("avahi: host name: %w", err)
	}
	return a, nil
}

func (a *avahi) Backend() string  { return "Avahi" }
func (a *avahi) Hostname() string { return a.hostname }

func (a *avahi) Register(ctx context.Context, s Service) (string, error) {
	iface := avahiIfaceUnspec
	if s.Interface != "" {
		ifi, err := net.InterfaceByName(s.Interface)
		if err != nil {
			return "", fmt.Errorf("avahi: %w", err)
		}
		iface = int32(ifi.Index)
	}
	txt := make([][]byte, len(s.TXT))
	for i, kv := range s.TXT {
		txt[i] = []byte(kv)
	}

	var path dbus.ObjectPath
	if err := a.server.Call(avahiServer+".EntryGroupNew", 0).Store(&path); err != nil {
		return "", fmt.Errorf("avahi: new entry group: %w", err)
	}
	group := a.conn.Object(avahiService, path)
	a.mu.Lock()
	a.group = group
	a.mu.Unlock()

	if err := a.conn.AddMatchSignal(
		dbus.WithMatchObjectPath(path),
		dbus.WithMatchInterface(avahiEntryGroup),
		dbus.WithMatchMember("StateChanged"),
	); err != nil {
		return "", fmt.Errorf("avahi: subscribe: %w", err)
	}
	signals := make(chan *dbus.Signal, 16)
	a.conn.Signal(signals)
	defer a.conn.RemoveSignal(signals)

	name := s.Name
	for attempt := 0; attempt < 10; attempt++ {
		if err := a.add(group, iface, name, s.Port, txt); err != nil {
			return "", err
		}
		state, err := waitState(ctx, signals, path)
		if err != nil {
			return "", err
		}
		switch state {
		case groupEstablished:
			return name, nil
		case groupCollision:
			var alt string
			if err := a.server.Call(avahiServer+".GetAlternativeServiceName", 0, name).Store(&alt); err != nil {
				return "", fmt.Errorf("avahi: alternative name: %w", err)
			}
			name = alt
			if err := group.Call(avahiEntryGroup+".Reset", 0).Err; err != nil {
				return "", fmt.Errorf("avahi: reset: %w", err)
			}
		default:
			return "", fmt.Errorf("avahi: registration failed (state %d)", state)
		}
	}
	return "", fmt.Errorf("avahi: could not find a free name for %q", s.Name)
}

func (a *avahi) add(group dbus.BusObject, iface int32, name string, port int, txt [][]byte) error {
	if err := group.Call(avahiEntryGroup+".AddService", 0,
		iface, avahiProtoUnspec, uint32(0), name, ServiceType, "", "", uint16(port), txt).Err; err != nil {
		return fmt.Errorf("avahi: add service: %w", err)
	}
	if err := group.Call(avahiEntryGroup+".AddServiceSubtype", 0,
		iface, avahiProtoUnspec, uint32(0), name, ServiceType, "", Subtype+"._sub."+ServiceType).Err; err != nil {
		return fmt.Errorf("avahi: add subtype: %w", err)
	}
	if err := group.Call(avahiEntryGroup+".Commit", 0).Err; err != nil {
		return fmt.Errorf("avahi: commit: %w", err)
	}
	return nil
}

// waitState waits for the entry group to settle in established, collision
// or failure.
func waitState(ctx context.Context, signals <-chan *dbus.Signal, path dbus.ObjectPath) (int32, error) {
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case sig := <-signals:
			if sig == nil || sig.Path != path || len(sig.Body) == 0 {
				continue
			}
			state, ok := sig.Body[0].(int32)
			if !ok {
				continue
			}
			if state == groupEstablished || state == groupCollision || state == groupFailure {
				return state, nil
			}
		case <-timeout.C:
			return 0, fmt.Errorf("avahi: no answer from avahi-daemon")
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
}

func (a *avahi) Close() error {
	a.mu.Lock()
	group := a.group
	a.group = nil
	a.mu.Unlock()
	if group != nil {
		group.Call(avahiEntryGroup+".Free", 0)
	}
	return a.conn.Close()
}
