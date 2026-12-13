package mdns

// The builtin backend is a small embedded mDNS responder (RFC 6762) and
// DNS-SD publisher (RFC 6763) for Linux hosts without avahi-daemon. It
// publishes one service: PTR records for _ipp._tcp, the _universal subtype
// and the _services._dns-sd._udp meta query, SRV and TXT for the instance,
// and A/AAAA for <hostname>.local. It probes before announcing, renames on
// conflict, and sends goodbye packets (TTL 0) on Close.

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// builtinPort is the mDNS port; a variable so tests can use a private one.
var builtinPort = 5353

var (
	mdnsGroup4 = net.IPv4(224, 0, 0, 251)
	mdnsGroup6 = net.ParseIP("ff02::fb")
)

const (
	typeA    = 1
	typePTR  = 12
	typeTXT  = 16
	typeAAAA = 28
	typeSRV  = 33
	typeANY  = 255

	classIN    = 1
	classFlush = 0x8000 // cache-flush bit in answers, unicast-response bit in questions

	flagResponse = 0x8000
	flagAA       = 0x0400

	// RFC 6762 §10: 120 s for records that carry a host name or address,
	// 75 min for the rest.
	ttlHost  = 120
	ttlOther = 4500

	probeCount    = 3
	probeInterval = 250 * time.Millisecond
)

// dnsName is a domain name as a list of labels. Labels are raw bytes, so an
// instance name may contain dots and spaces.
type dnsName []string

func newName(labels ...string) dnsName { return dnsName(labels) }

func (n dnsName) equal(o dnsName) bool {
	if len(n) != len(o) {
		return false
	}
	for i := range n {
		if !strings.EqualFold(n[i], o[i]) {
			return false
		}
	}
	return true
}

func (n dnsName) String() string {
	parts := make([]string, len(n))
	for i, l := range n {
		parts[i] = strings.ReplaceAll(l, ".", `\.`)
	}
	return strings.Join(parts, ".") + "."
}

type question struct {
	name    dnsName
	typ     uint16
	unicast bool
}

type record struct {
	name   dnsName
	typ    uint16
	flush  bool
	ttl    uint32
	data   []byte  // rdata, or the fixed part before target for SRV
	target dnsName // PTR and SRV target
}

func (r record) sameData(o record) bool {
	return r.typ == o.typ && bytes.Equal(r.data, o.data) && r.target.equal(o.target)
}

type message struct {
	id, flags                      uint16
	questions                      []question
	answers, authority, additional []record
}

// pack encodes m with name compression.
func (m *message) pack() []byte {
	p := packer{names: map[string]int{}}
	h := make([]byte, 12)
	binary.BigEndian.PutUint16(h[0:], m.id)
	binary.BigEndian.PutUint16(h[2:], m.flags)
	binary.BigEndian.PutUint16(h[4:], uint16(len(m.questions)))
	binary.BigEndian.PutUint16(h[6:], uint16(len(m.answers)))
	binary.BigEndian.PutUint16(h[8:], uint16(len(m.authority)))
	binary.BigEndian.PutUint16(h[10:], uint16(len(m.additional)))
	p.buf = h
	for _, q := range m.questions {
		p.name(q.name)
		class := uint16(classIN)
		if q.unicast {
			class |= classFlush
		}
		p.buf = binary.BigEndian.AppendUint16(p.buf, q.typ)
		p.buf = binary.BigEndian.AppendUint16(p.buf, class)
	}
	for _, sec := range [][]record{m.answers, m.authority, m.additional} {
		for _, r := range sec {
			p.record(r)
		}
	}
	return p.buf
}

type packer struct {
	buf   []byte
	names map[string]int
}

func (p *packer) name(n dnsName) {
	for i := range n {
		key := strings.ToLower(strings.Join(n[i:], "\x00"))
		if off, ok := p.names[key]; ok {
			p.buf = append(p.buf, byte(0xC0|off>>8), byte(off))
			return
		}
		if len(p.buf) < 0x3FFF {
			p.names[key] = len(p.buf)
		}
		p.buf = append(p.buf, byte(len(n[i])))
		p.buf = append(p.buf, n[i]...)
	}
	p.buf = append(p.buf, 0)
}

func (p *packer) record(r record) {
	p.name(r.name)
	class := uint16(classIN)
	if r.flush {
		class |= classFlush
	}
	p.buf = binary.BigEndian.AppendUint16(p.buf, r.typ)
	p.buf = binary.BigEndian.AppendUint16(p.buf, class)
	p.buf = binary.BigEndian.AppendUint32(p.buf, r.ttl)
	lenAt := len(p.buf)
	p.buf = append(p.buf, 0, 0)
	p.buf = append(p.buf, r.data...)
	if r.typ == typePTR || r.typ == typeSRV {
		p.name(r.target)
	}
	binary.BigEndian.PutUint16(p.buf[lenAt:], uint16(len(p.buf)-lenAt-2))
}

var errMalformed = errors.New("malformed DNS message")

// unpack decodes a DNS message. Record classes other than IN are skipped.
func unpack(b []byte) (*message, error) {
	if len(b) < 12 {
		return nil, errMalformed
	}
	m := &message{
		id:    binary.BigEndian.Uint16(b[0:]),
		flags: binary.BigEndian.Uint16(b[2:]),
	}
	counts := [4]int{}
	for i := range counts {
		counts[i] = int(binary.BigEndian.Uint16(b[4+2*i:]))
	}
	off := 12
	for i := 0; i < counts[0]; i++ {
		n, next, err := readName(b, off)
		if err != nil || next+4 > len(b) {
			return nil, errMalformed
		}
		class := binary.BigEndian.Uint16(b[next+2:])
		m.questions = append(m.questions, question{
			name:    n,
			typ:     binary.BigEndian.Uint16(b[next:]),
			unicast: class&classFlush != 0,
		})
		off = next + 4
	}
	sections := []*[]record{&m.answers, &m.authority, &m.additional}
	for s, sec := range sections {
		for i := 0; i < counts[s+1]; i++ {
			r, next, err := readRecord(b, off)
			if err != nil {
				return nil, err
			}
			off = next
			if r != nil {
				*sec = append(*sec, *r)
			}
		}
	}
	return m, nil
}

func readRecord(b []byte, off int) (*record, int, error) {
	n, off, err := readName(b, off)
	if err != nil || off+10 > len(b) {
		return nil, 0, errMalformed
	}
	r := &record{
		name: n,
		typ:  binary.BigEndian.Uint16(b[off:]),
		ttl:  binary.BigEndian.Uint32(b[off+4:]),
	}
	class := binary.BigEndian.Uint16(b[off+2:])
	r.flush = class&classFlush != 0
	rdlen := int(binary.BigEndian.Uint16(b[off+8:]))
	start := off + 10
	end := start + rdlen
	if end > len(b) {
		return nil, 0, errMalformed
	}
	if class&^classFlush != classIN {
		return nil, end, nil
	}
	switch r.typ {
	case typePTR:
		if r.target, _, err = readName(b, start); err != nil {
			return nil, 0, err
		}
	case typeSRV:
		if rdlen < 7 {
			return nil, 0, errMalformed
		}
		r.data = append([]byte(nil), b[start:start+6]...)
		if r.target, _, err = readName(b, start+6); err != nil {
			return nil, 0, err
		}
	default:
		r.data = append([]byte(nil), b[start:end]...)
	}
	return r, end, nil
}

// readName reads a possibly compressed name at off and returns the offset
// just past it.
func readName(b []byte, off int) (dnsName, int, error) {
	var n dnsName
	end := -1
	for hops := 0; ; {
		if off >= len(b) {
			return nil, 0, errMalformed
		}
		l := int(b[off])
		switch {
		case l == 0:
			if end < 0 {
				end = off + 1
			}
			return n, end, nil
		case l&0xC0 == 0xC0:
			if off+1 >= len(b) {
				return nil, 0, errMalformed
			}
			if end < 0 {
				end = off + 2
			}
			off = (l&0x3F)<<8 | int(b[off+1])
			if hops++; hops > 32 {
				return nil, 0, errMalformed
			}
		case l&0xC0 != 0:
			return nil, 0, errMalformed
		default:
			if off+1+l > len(b) || len(n) >= 127 {
				return nil, 0, errMalformed
			}
			n = append(n, string(b[off+1:off+1+l]))
			off += 1 + l
		}
	}
}

// encodeTXT builds TXT rdata from key=value strings.
func encodeTXT(kvs []string) ([]byte, error) {
	if len(kvs) == 0 {
		return []byte{0}, nil
	}
	var b []byte
	for _, kv := range kvs {
		if len(kv) == 0 || len(kv) > 255 {
			return nil, fmt.Errorf("TXT entry %q must be 1..255 bytes", kv)
		}
		b = append(b, byte(len(kv)))
		b = append(b, kv...)
	}
	return b, nil
}

// hostLabel turns the system host name into a valid DNS label.
func hostLabel(h string) string {
	h, _, _ = strings.Cut(h, ".")
	var sb strings.Builder
	for _, c := range h {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-':
			sb.WriteRune(c)
		default:
			sb.WriteByte('-')
		}
	}
	s := strings.Trim(sb.String(), "-")
	if len(s) > 63 {
		s = s[:63]
	}
	if s == "" {
		s = "air-hole"
	}
	return s
}

// Responder states.
const (
	stateIdle = iota
	stateProbing
	stateAnnounced
	stateClosed
)

type builtin struct {
	conn4 *ipv4.PacketConn
	conn6 *ipv6.PacketConn

	// addrs lists the addresses to publish for an interface; isLocal
	// reports whether an address belongs to this machine. Variables for
	// tests.
	addrs   func(ifindex int) []net.IP
	isLocal func(net.IP) bool

	done chan struct{}
	wg   sync.WaitGroup

	mu        sync.Mutex // guards the fields below and serializes sends
	state     int
	hostBase  string
	host      string
	ifaces    []int
	joined    map[int]bool
	instance  string
	port      int
	txt       []byte
	shareHost bool
	probeCh   chan *message
}

func newBuiltin() (*builtin, error) {
	h, _ := os.Hostname()
	b := &builtin{
		addrs:   interfaceAddrs,
		isLocal: isLocalAddr,
		done:    make(chan struct{}),
		joined:  map[int]bool{},
	}
	b.hostBase = hostLabel(h)
	b.host = b.hostBase

	ifs, err := multicastInterfaces()
	if err != nil {
		return nil, fmt.Errorf("builtin mDNS: %w", err)
	}
	lc := net.ListenConfig{Control: reuseAddr}
	var errs []error
	if c, err := lc.ListenPacket(context.Background(), "udp4", ":"+strconv.Itoa(builtinPort)); err == nil {
		p := ipv4.NewPacketConn(c)
		p.SetControlMessage(ipv4.FlagInterface, true)
		p.SetMulticastTTL(255)
		p.SetMulticastLoopback(true)
		b.conn4 = p
	} else {
		errs = append(errs, err)
	}
	if c, err := lc.ListenPacket(context.Background(), "udp6", ":"+strconv.Itoa(builtinPort)); err == nil {
		p := ipv6.NewPacketConn(c)
		p.SetControlMessage(ipv6.FlagInterface, true)
		p.SetMulticastHopLimit(255)
		p.SetMulticastLoopback(true)
		b.conn6 = p
	} else {
		errs = append(errs, err)
	}
	if b.conn4 == nil && b.conn6 == nil {
		return nil, fmt.Errorf("builtin mDNS: cannot bind UDP port %d: %w", builtinPort, errors.Join(errs...))
	}
	for _, ifi := range ifs {
		b.join(ifi)
	}
	if len(b.joined) == 0 {
		b.closeConns()
		return nil, fmt.Errorf("builtin mDNS: no multicast-capable network interface: %w", errUnavailable)
	}
	if b.conn4 != nil {
		b.wg.Add(1)
		go b.read4()
	}
	if b.conn6 != nil {
		b.wg.Add(1)
		go b.read6()
	}
	return b, nil
}

// reuseAddr lets the responder share port 5353 with other mDNS stacks on
// the same host (Avahi, browsers, Chromium, …).
func reuseAddr(_, _ string, c syscall.RawConn) error {
	var serr error
	err := c.Control(func(fd uintptr) {
		serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
		if serr == nil {
			// Best effort: not every peer sets it, and SO_REUSEADDR
			// suffices for UDP on Linux.
			unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
		}
	})
	if err != nil {
		return err
	}
	return serr
}

func multicastInterfaces() ([]net.Interface, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var ifs []net.Interface
	for _, ifi := range all {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 ||
			ifi.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		ifs = append(ifs, ifi)
	}
	return ifs, nil
}

// join joins the mDNS groups on ifi; it reports whether any family worked.
func (b *builtin) join(ifi net.Interface) bool {
	ok := false
	if b.conn4 != nil && b.conn4.JoinGroup(&ifi, &net.UDPAddr{IP: mdnsGroup4}) == nil {
		ok = true
	}
	if b.conn6 != nil && b.conn6.JoinGroup(&ifi, &net.UDPAddr{IP: mdnsGroup6}) == nil {
		ok = true
	}
	if ok {
		b.joined[ifi.Index] = true
	}
	return ok
}

func interfaceAddrs(ifindex int) []net.IP {
	ifi, err := net.InterfaceByIndex(ifindex)
	if err != nil {
		return nil
	}
	addrs, err := ifi.Addrs()
	if err != nil {
		return nil
	}
	var ips []net.IP
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() {
			ips = append(ips, n.IP)
		}
	}
	return ips
}

func isLocalAddr(ip net.IP) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

func (b *builtin) Backend() string { return "built-in mDNS responder" }

func (b *builtin) Hostname() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.host + ".local"
}

// Names of the published records.
var (
	nameType     = newName("_ipp", "_tcp", "local")
	nameSubtype  = newName(Subtype, "_sub", "_ipp", "_tcp", "local")
	nameServices = newName("_services", "_dns-sd", "_udp", "local")
)

func (b *builtin) instanceName() dnsName { return newName(b.instance, "_ipp", "_tcp", "local") }
func (b *builtin) hostName() dnsName     { return newName(b.host, "local") }

func (b *builtin) srv() record {
	data := make([]byte, 6)
	binary.BigEndian.PutUint16(data[4:], uint16(b.port))
	return record{name: b.instanceName(), typ: typeSRV, flush: true, ttl: ttlHost, data: data, target: b.hostName()}
}

func (b *builtin) txtRecord() record {
	return record{name: b.instanceName(), typ: typeTXT, flush: true, ttl: ttlOther, data: b.txt}
}

// addrRecords returns A/AAAA records for the interface, or none when
// another responder on this machine owns the host name.
func (b *builtin) addrRecords(ifindex int) []record {
	if b.shareHost {
		return nil
	}
	var rs []record
	for _, ip := range b.addrs(ifindex) {
		if ip4 := ip.To4(); ip4 != nil {
			rs = append(rs, record{name: b.hostName(), typ: typeA, flush: true, ttl: ttlHost, data: []byte(ip4)})
		} else if ip16 := ip.To16(); ip16 != nil {
			rs = append(rs, record{name: b.hostName(), typ: typeAAAA, flush: true, ttl: ttlHost, data: []byte(ip16)})
		}
	}
	return rs
}

// allRecords is the full record set as published on one interface.
func (b *builtin) allRecords(ifindex int) []record {
	inst := b.instanceName()
	rs := []record{
		{name: nameType, typ: typePTR, ttl: ttlOther, target: inst},
		{name: nameSubtype, typ: typePTR, ttl: ttlOther, target: inst},
		{name: nameServices, typ: typePTR, ttl: ttlOther, target: nameType},
		b.srv(),
		b.txtRecord(),
	}
	return append(rs, b.addrRecords(ifindex)...)
}

// answer builds the response to query q received on ifindex, or nil if
// there is nothing to say. Caller holds b.mu.
func (b *builtin) answer(q *message, ifindex int) *message {
	all := b.allRecords(ifindex)
	var answers []record
	has := func(list []record, r record) bool {
		for _, o := range list {
			if o.name.equal(r.name) && o.sameData(r) {
				return true
			}
		}
		return false
	}
	known := func(r record) bool {
		for _, k := range q.answers {
			if k.name.equal(r.name) && k.sameData(r) && k.ttl >= r.ttl/2 {
				return true
			}
		}
		return false
	}
	for _, qq := range q.questions {
		for _, r := range all {
			if r.name.equal(qq.name) && (qq.typ == r.typ || qq.typ == typeANY) && !known(r) && !has(answers, r) {
				answers = append(answers, r)
			}
		}
	}
	if len(answers) == 0 {
		return nil
	}
	inst := b.instanceName()
	var extra []record
	add := func(r record) {
		if !has(answers, r) && !has(extra, r) && !known(r) {
			extra = append(extra, r)
		}
	}
	for _, r := range answers {
		switch {
		case r.typ == typePTR && r.target.equal(inst):
			add(b.srv())
			add(b.txtRecord())
			for _, a := range b.addrRecords(ifindex) {
				add(a)
			}
		case r.typ == typeSRV:
			for _, a := range b.addrRecords(ifindex) {
				add(a)
			}
		}
	}
	return &message{flags: flagResponse | flagAA, answers: answers, additional: extra}
}

// legacy adapts a response for a one-shot (non-5353) querier, RFC 6762 §6.7.
func legacy(resp, q *message) *message {
	fix := func(rs []record) []record {
		out := make([]record, len(rs))
		for i, r := range rs {
			r.flush = false
			r.ttl = min(r.ttl, 10)
			out[i] = r
		}
		return out
	}
	return &message{
		id:         q.id,
		flags:      resp.flags,
		questions:  q.questions,
		answers:    fix(resp.answers),
		additional: fix(resp.additional),
	}
}

// conflicts inspects a response received while probing. Caller holds b.mu.
func (b *builtin) conflicts(m *message) (instance, host, shared bool) {
	inst, hn := b.instanceName(), b.hostName()
	srv, txt := b.srv(), b.txtRecord()
	for _, sec := range [][]record{m.answers, m.additional} {
		for _, r := range sec {
			if r.ttl == 0 {
				continue
			}
			switch {
			case r.name.equal(inst) && r.typ == typeSRV:
				instance = instance || !r.sameData(srv)
			case r.name.equal(inst) && r.typ == typeTXT:
				instance = instance || !r.sameData(txt)
			case r.name.equal(hn) && (r.typ == typeA || r.typ == typeAAAA):
				if b.isLocal(net.IP(r.data)) {
					// Avahi or another responder on this machine already
					// publishes our addresses under this name: share it.
					shared = true
				} else {
					host = true
				}
			}
		}
	}
	return instance, host, shared
}

func (b *builtin) Register(ctx context.Context, s Service) (string, error) {
	if len(s.Name) == 0 || len(s.Name) > 63 {
		return "", fmt.Errorf("builtin mDNS: service name %q must be 1..63 bytes", s.Name)
	}
	if s.Port <= 0 || s.Port > 65535 {
		return "", fmt.Errorf("builtin mDNS: bad port %d", s.Port)
	}
	txt, err := encodeTXT(s.TXT)
	if err != nil {
		return "", fmt.Errorf("builtin mDNS: %w", err)
	}

	b.mu.Lock()
	if b.state != stateIdle {
		b.mu.Unlock()
		return "", errors.New("builtin mDNS: already registered")
	}
	b.ifaces = nil
	if s.Interface != "" {
		ifi, err := net.InterfaceByName(s.Interface)
		if err != nil {
			b.mu.Unlock()
			return "", fmt.Errorf("builtin mDNS: %w", err)
		}
		if !b.joined[ifi.Index] && !b.join(*ifi) {
			b.mu.Unlock()
			return "", fmt.Errorf("builtin mDNS: cannot use interface %s for multicast", s.Interface)
		}
		b.ifaces = []int{ifi.Index}
	} else {
		for idx := range b.joined {
			b.ifaces = append(b.ifaces, idx)
		}
	}
	b.port, b.txt = s.Port, txt
	b.state = stateProbing
	b.probeCh = make(chan *message, 64)
	b.mu.Unlock()

	name, err := b.probeLoop(ctx, s.Name)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		if b.state == stateProbing {
			b.state = stateIdle
		}
		return "", err
	}
	if b.state != stateProbing {
		return "", errors.New("builtin mDNS: closed")
	}
	b.state = stateAnnounced
	b.announce(ttlFull)
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		// RFC 6762 §8.3: at least two announcements, one second apart.
		for _, d := range []time.Duration{time.Second, 2 * time.Second} {
			select {
			case <-b.done:
				return
			case <-time.After(d):
			}
			b.mu.Lock()
			if b.state == stateAnnounced {
				b.announce(ttlFull)
			}
			b.mu.Unlock()
		}
	}()
	return name, nil
}

// probeLoop probes until the instance and host names are uncontested
// (RFC 6762 §8.1), renaming on conflict.
func (b *builtin) probeLoop(ctx context.Context, base string) (string, error) {
	name := base
	for n, hostN := 2, 2; n < 100 && hostN < 100; {
		b.mu.Lock()
		b.instance = name
		b.mu.Unlock()
		inst, host, err := b.probe(ctx)
		if err != nil {
			return "", err
		}
		if !inst && !host {
			return name, nil
		}
		b.mu.Lock()
		if inst {
			suffix := " (" + strconv.Itoa(n) + ")"
			n++
			name = base
			if len(name)+len(suffix) > 63 {
				name = name[:63-len(suffix)]
			}
			name += suffix
		}
		if host {
			suffix := "-" + strconv.Itoa(hostN)
			hostN++
			h := b.hostBase
			if len(h)+len(suffix) > 63 {
				h = h[:63-len(suffix)]
			}
			b.host = h + suffix
		}
		b.mu.Unlock()
		// Back off a little so a stream of conflicts can't flood the link.
		if err := sleepCtx(ctx, 100*time.Millisecond); err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("builtin mDNS: could not find a free name for %q", base)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// probe sends three probes and reports conflicts.
func (b *builtin) probe(ctx context.Context) (instConflict, hostConflict bool, err error) {
	if err := sleepCtx(ctx, rand.N(probeInterval)); err != nil {
		return false, false, err
	}
	for i := 0; i < probeCount; i++ {
		b.mu.Lock()
		for _, idx := range b.ifaces {
			qs := []question{{name: b.instanceName(), typ: typeANY}}
			auth := []record{b.srv(), b.txtRecord()}
			if !b.shareHost {
				qs = append(qs, question{name: b.hostName(), typ: typeANY})
				auth = append(auth, b.addrRecords(idx)...)
			}
			b.sendMulticast(&message{questions: qs, authority: auth}, idx)
		}
		b.mu.Unlock()

		t := time.NewTimer(probeInterval)
	wait:
		for {
			select {
			case m := <-b.probeCh:
				b.mu.Lock()
				inst, host, shared := b.conflicts(m)
				if shared {
					b.shareHost = true
				}
				b.mu.Unlock()
				instConflict = instConflict || inst
				hostConflict = hostConflict || host
			case <-t.C:
				break wait
			case <-ctx.Done():
				t.Stop()
				return false, false, ctx.Err()
			case <-b.done:
				t.Stop()
				return false, false, errors.New("builtin mDNS: closed")
			}
		}
		if instConflict || hostConflict {
			return instConflict, hostConflict, nil
		}
	}
	return false, false, nil
}

type ttlMode int

const (
	ttlFull ttlMode = iota
	ttlGoodbye
)

// announce multicasts the whole record set on every selected interface.
// Caller holds b.mu.
func (b *builtin) announce(mode ttlMode) {
	for _, idx := range b.ifaces {
		rs := b.allRecords(idx)
		if mode == ttlGoodbye {
			// Keep the _services meta PTR: other _ipp._tcp services on
			// the link may still exist.
			kept := rs[:0]
			for _, r := range rs {
				if !r.name.equal(nameServices) {
					r.ttl = 0
					kept = append(kept, r)
				}
			}
			rs = kept
		}
		b.sendMulticast(&message{flags: flagResponse | flagAA, answers: rs}, idx)
	}
}

// sendMulticast sends m to the mDNS groups on interface ifindex over both
// address families.
func (b *builtin) sendMulticast(m *message, ifindex int) {
	pkt := m.pack()
	if b.conn4 != nil {
		b.conn4.WriteTo(pkt, &ipv4.ControlMessage{IfIndex: ifindex}, &net.UDPAddr{IP: mdnsGroup4, Port: builtinPort})
	}
	if b.conn6 != nil {
		b.conn6.WriteTo(pkt, &ipv6.ControlMessage{IfIndex: ifindex}, &net.UDPAddr{IP: mdnsGroup6, Port: builtinPort, Zone: strconv.Itoa(ifindex)})
	}
}

func (b *builtin) read4() {
	defer b.wg.Done()
	buf := make([]byte, 9000)
	for {
		n, cm, src, err := b.conn4.ReadFrom(buf)
		if err != nil {
			if b.isClosed() {
				return
			}
			continue
		}
		if cm == nil {
			continue
		}
		b.handle(buf[:n], cm.IfIndex, src, false)
	}
}

func (b *builtin) read6() {
	defer b.wg.Done()
	buf := make([]byte, 9000)
	for {
		n, cm, src, err := b.conn6.ReadFrom(buf)
		if err != nil {
			if b.isClosed() {
				return
			}
			continue
		}
		if cm == nil {
			continue
		}
		b.handle(buf[:n], cm.IfIndex, src, true)
	}
}

func (b *builtin) isClosed() bool {
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

func (b *builtin) selected(ifindex int) bool {
	for _, idx := range b.ifaces {
		if idx == ifindex {
			return true
		}
	}
	return false
}

func (b *builtin) handle(pkt []byte, ifindex int, src net.Addr, v6 bool) {
	m, err := unpack(pkt)
	if err != nil || (m.flags>>11)&0xF != 0 { // malformed, or opcode not QUERY
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.selected(ifindex) {
		return
	}
	if m.flags&flagResponse != 0 {
		if b.state == stateProbing {
			select {
			case b.probeCh <- m:
			default:
			}
		}
		// Conflicts after announcement are not handled (see Close).
		return
	}
	if b.state != stateAnnounced {
		return
	}
	resp := b.answer(m, ifindex)
	if resp == nil {
		return
	}
	if ua, ok := src.(*net.UDPAddr); ok && ua.Port != builtinPort {
		pkt := legacy(resp, m).pack()
		if v6 {
			b.conn6.WriteTo(pkt, nil, ua)
		} else {
			b.conn4.WriteTo(pkt, nil, ua)
		}
		return
	}
	send := func() {
		pkt := resp.pack()
		if v6 {
			b.conn6.WriteTo(pkt, &ipv6.ControlMessage{IfIndex: ifindex}, &net.UDPAddr{IP: mdnsGroup6, Port: builtinPort, Zone: strconv.Itoa(ifindex)})
		} else {
			b.conn4.WriteTo(pkt, &ipv4.ControlMessage{IfIndex: ifindex}, &net.UDPAddr{IP: mdnsGroup4, Port: builtinPort})
		}
	}
	shared := false
	for _, r := range resp.answers {
		shared = shared || !r.flush
	}
	if !shared {
		send()
		return
	}
	// RFC 6762 §6: delay answers with shared records by 20–120 ms so that
	// several responders don't collide.
	time.AfterFunc(20*time.Millisecond+rand.N(100*time.Millisecond), func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.state == stateAnnounced {
			send()
		}
	})
}

// Close sends goodbye packets (TTL 0) so that caches drop the service at
// once (F-D3), then releases the sockets.
func (b *builtin) Close() error {
	b.mu.Lock()
	if b.state == stateClosed {
		b.mu.Unlock()
		return nil
	}
	announced := b.state == stateAnnounced
	b.state = stateClosed
	close(b.done)
	if announced {
		b.announce(ttlGoodbye)
	}
	b.mu.Unlock()
	if announced {
		// A second goodbye in case the first was lost.
		time.Sleep(100 * time.Millisecond)
		b.mu.Lock()
		b.announce(ttlGoodbye)
		b.mu.Unlock()
	}
	b.closeConns()
	b.wg.Wait()
	return nil
}

func (b *builtin) closeConns() {
	if b.conn4 != nil {
		b.conn4.Close()
	}
	if b.conn6 != nil {
		b.conn6.Close()
	}
}
