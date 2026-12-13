package mdns

import (
	"context"
	"net"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/ipv4"
)

// testResponder returns a builtin with registration state filled in and no
// sockets, for exercising the pure logic.
func testResponder(t *testing.T) *builtin {
	t.Helper()
	txt, err := encodeTXT([]string{"rp=ipp/print", "UUID=x"})
	if err != nil {
		t.Fatal(err)
	}
	return &builtin{
		host:     "mbp",
		hostBase: "mbp",
		instance: "air-hole @ mbp",
		port:     8631,
		txt:      txt,
		ifaces:   []int{2},
		state:    stateAnnounced,
		addrs: func(int) []net.IP {
			return []net.IP{net.ParseIP("192.168.1.10"), net.ParseIP("fe80::1")}
		},
		isLocal: func(ip net.IP) bool { return ip.Equal(net.ParseIP("192.168.1.10")) },
		done:    make(chan struct{}),
	}
}

func TestPackUnpackRoundTrip(t *testing.T) {
	b := testResponder(t)
	b.instance = "a.b @ host" // dots inside a label must survive
	m := &message{
		id:        7,
		flags:     flagResponse | flagAA,
		questions: []question{{name: nameType, typ: typePTR, unicast: true}},
		answers:   b.allRecords(2),
	}
	pkt := m.pack()
	got, err := unpack(pkt)
	if err != nil {
		t.Fatal(err)
	}
	if got.id != 7 || got.flags != m.flags || len(got.questions) != 1 || !got.questions[0].unicast {
		t.Fatalf("header/questions mangled: %+v", got)
	}
	if len(got.answers) != len(m.answers) {
		t.Fatalf("got %d answers, want %d", len(got.answers), len(m.answers))
	}
	for i, r := range m.answers {
		g := got.answers[i]
		if !g.name.equal(r.name) || !g.sameData(r) || g.ttl != r.ttl || g.flush != r.flush {
			t.Errorf("answer %d: got %v %d %v, want %v %d %v", i, g.name, g.typ, g.target, r.name, r.typ, r.target)
		}
	}
	if got.answers[0].target[0] != "a.b @ host" {
		t.Errorf("instance label = %q", got.answers[0].target[0])
	}
	// Compression must make the packet smaller than the sum of its names.
	if !strings.Contains(string(pkt), "\xc0") {
		t.Error("no compression pointers in packet")
	}
}

func TestUnpackMalformed(t *testing.T) {
	for _, pkt := range [][]byte{
		nil,
		make([]byte, 11),
		{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 5, 'a'},                       // truncated label
		{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0xC0, 12, 0, 1, 0, 1},         // pointer loop
		{0, 0, 0x84, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0, 0}, // short record
	} {
		if _, err := unpack(pkt); err == nil {
			t.Errorf("unpack(%x) succeeded", pkt)
		}
	}
}

func query(qs ...question) *message { return &message{questions: qs} }

func names(rs []record) []string {
	var s []string
	for _, r := range rs {
		s = append(s, r.name.String()+"/"+map[uint16]string{typeA: "A", typePTR: "PTR", typeTXT: "TXT", typeAAAA: "AAAA", typeSRV: "SRV"}[r.typ])
	}
	return s
}

func TestAnswerPTR(t *testing.T) {
	b := testResponder(t)
	for _, n := range []dnsName{nameType, nameSubtype, newName("_IPP", "_TCP", "LOCAL")} {
		resp := b.answer(query(question{name: n, typ: typePTR}), 2)
		if resp == nil || len(resp.answers) != 1 || resp.answers[0].typ != typePTR {
			t.Fatalf("%v: answers %v", n, resp)
		}
		if !resp.answers[0].target.equal(b.instanceName()) {
			t.Errorf("%v: PTR target %v", n, resp.answers[0].target)
		}
		want := []string{
			`air-hole @ mbp._ipp._tcp.local./SRV`,
			`air-hole @ mbp._ipp._tcp.local./TXT`,
			`mbp.local./A`,
			`mbp.local./AAAA`,
		}
		if got := names(resp.additional); !slices.Equal(got, want) {
			t.Errorf("%v: additional %v, want %v", n, got, want)
		}
		if resp.flags != flagResponse|flagAA || resp.id != 0 {
			t.Errorf("flags %x id %d", resp.flags, resp.id)
		}
	}
	meta := b.answer(query(question{name: nameServices, typ: typePTR}), 2)
	if meta == nil || !meta.answers[0].target.equal(nameType) {
		t.Errorf("meta query: %v", meta)
	}
}

func TestAnswerOther(t *testing.T) {
	b := testResponder(t)
	if r := b.answer(query(question{name: newName("_http", "_tcp", "local"), typ: typePTR}), 2); r != nil {
		t.Errorf("foreign type answered: %v", names(r.answers))
	}
	r := b.answer(query(question{name: b.instanceName(), typ: typeANY}), 2)
	if got := names(r.answers); !slices.Equal(got, []string{`air-hole @ mbp._ipp._tcp.local./SRV`, `air-hole @ mbp._ipp._tcp.local./TXT`}) {
		t.Errorf("ANY instance: %v", got)
	}
	if got := names(r.additional); !slices.Equal(got, []string{"mbp.local./A", "mbp.local./AAAA"}) {
		t.Errorf("ANY instance additional: %v", got)
	}
	r = b.answer(query(question{name: newName("MBP", "local"), typ: typeA}), 2)
	if got := names(r.answers); !slices.Equal(got, []string{"mbp.local./A"}) {
		t.Errorf("A query: %v", got)
	}
	// Sharing the host name with Avahi: no address records of our own.
	b.shareHost = true
	if r := b.answer(query(question{name: b.hostName(), typ: typeA}), 2); r != nil {
		t.Errorf("shared host answered A: %v", names(r.answers))
	}
}

func TestKnownAnswerSuppression(t *testing.T) {
	b := testResponder(t)
	q := query(question{name: nameType, typ: typePTR})
	known := b.allRecords(2)[0]
	q.answers = []record{known}
	if r := b.answer(q, 2); r != nil {
		t.Errorf("known answer not suppressed: %v", names(r.answers))
	}
	known.ttl = ttlOther/2 - 1
	q.answers = []record{known}
	if r := b.answer(q, 2); r == nil {
		t.Error("answer with less than half TTL left was suppressed")
	}
}

func TestLegacyUnicast(t *testing.T) {
	b := testResponder(t)
	q := query(question{name: nameType, typ: typePTR})
	q.id = 4242
	l := legacy(b.answer(q, 2), q)
	if l.id != 4242 || len(l.questions) != 1 {
		t.Errorf("id %d questions %d", l.id, len(l.questions))
	}
	for _, r := range append(l.answers, l.additional...) {
		if r.flush || r.ttl > 10 {
			t.Errorf("%v: flush %v ttl %d", r.name, r.flush, r.ttl)
		}
	}
}

func TestConflicts(t *testing.T) {
	b := testResponder(t)
	srv := b.srv()
	other := srv
	other.target = newName("other", "local")
	cases := []struct {
		name               string
		recs               []record
		inst, host, shared bool
	}{
		{"identical", []record{srv, b.txtRecord()}, false, false, false},
		{"other SRV", []record{other}, true, false, false},
		{"goodbye ignored", []record{func() record { r := other; r.ttl = 0; return r }()}, false, false, false},
		{"foreign address", []record{{name: b.hostName(), typ: typeA, ttl: 120, data: []byte{10, 0, 0, 9}}}, false, true, false},
		{"local address", []record{{name: b.hostName(), typ: typeA, ttl: 120, data: []byte{192, 168, 1, 10}}}, false, false, true},
		{"unrelated", []record{{name: newName("x", "local"), typ: typeA, ttl: 120, data: []byte{10, 0, 0, 9}}}, false, false, false},
	}
	for _, c := range cases {
		inst, host, shared := b.conflicts(&message{flags: flagResponse, answers: c.recs})
		if inst != c.inst || host != c.host || shared != c.shared {
			t.Errorf("%s: got %v %v %v, want %v %v %v", c.name, inst, host, shared, c.inst, c.host, c.shared)
		}
	}
}

func TestHostLabelAndTXT(t *testing.T) {
	for in, want := range map[string]string{
		"mbp.example.com": "mbp",
		"My_Box":          "My-Box",
		"":                "air-hole",
		"..":              "air-hole",
	} {
		if got := hostLabel(in); got != want {
			t.Errorf("hostLabel(%q) = %q, want %q", in, got, want)
		}
	}
	if b, _ := encodeTXT(nil); string(b) != "\x00" {
		t.Errorf("empty TXT = %q", b)
	}
	if b, _ := encodeTXT([]string{"a=1", "bb=2"}); string(b) != "\x03a=1\x04bb=2" {
		t.Errorf("TXT = %q", b)
	}
	if _, err := encodeTXT([]string{strings.Repeat("x", 256)}); err == nil {
		t.Error("oversized TXT entry accepted")
	}
}

func TestBackendsIncludesBuiltin(t *testing.T) {
	if !slices.Contains(Backends, "builtin") {
		t.Errorf("Backends = %v", Backends)
	}
}

// TestBuiltinMulticast runs the responder on a private port and queries it
// over real multicast. Skipped when the host has no usable interface.
func TestBuiltinMulticast(t *testing.T) {
	// The built-in responder is the Linux fallback; macOS always uses the
	// system mDNSResponder, and its CI runners don't loop multicast back.
	if runtime.GOOS != "linux" {
		t.Skip("built-in responder is used on Linux only")
	}
	old := builtinPort
	builtinPort = 35353
	defer func() { builtinPort = old }()

	b, err := newBuiltin()
	if err != nil {
		t.Skipf("no multicast: %v", err)
	}
	defer b.Close()

	// A plain querier on the same port.
	lc := net.ListenConfig{Control: reuseAddr}
	c, err := lc.ListenPacket(context.Background(), "udp4", ":35353")
	if err != nil {
		t.Skipf("listen: %v", err)
	}
	defer c.Close()
	p := ipv4.NewPacketConn(c)
	ifs, _ := multicastInterfaces()
	var ifi *net.Interface
	for i := range ifs {
		if p.JoinGroup(&ifs[i], &net.UDPAddr{IP: mdnsGroup4}) == nil && ifi == nil {
			ifi = &ifs[i]
		}
	}
	if ifi == nil {
		t.Skip("cannot join the mDNS group")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	name, err := b.Register(ctx, Service{Name: "it test", Port: 1234, TXT: []string{"a=b"}, Interface: ifi.Name})
	if err != nil {
		t.Fatal(err)
	}
	if name != "it test" {
		t.Errorf("registered as %q", name)
	}

	p.SetMulticastInterface(ifi)
	q := (&message{questions: []question{{name: nameSubtype, typ: typePTR}}}).pack()
	deadline := time.Now().Add(5 * time.Second)
	buf := make([]byte, 9000)
	for time.Now().Before(deadline) {
		p.WriteTo(q, nil, &net.UDPAddr{IP: mdnsGroup4, Port: 35353})
		c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		for {
			n, _, _, err := p.ReadFrom(buf)
			if err != nil {
				break
			}
			m, err := unpack(buf[:n])
			if err != nil || m.flags&flagResponse == 0 {
				continue
			}
			for _, r := range m.answers {
				if r.typ == typePTR && r.name.equal(nameSubtype) && r.target[0] == "it test" {
					return
				}
			}
		}
	}
	t.Fatal("no answer to the subtype PTR query")
}

// TestBuiltinAvahiBrowse checks the real thing with avahi-browse as an
// independent client. It needs a running avahi-daemon and binds port 5353
// alongside it; enable with AIRHOLE_MDNS_IT=1.
func TestBuiltinAvahiBrowse(t *testing.T) {
	if os.Getenv("AIRHOLE_MDNS_IT") != "1" {
		t.Skip("set AIRHOLE_MDNS_IT=1 to run")
	}
	if _, err := exec.LookPath("avahi-browse"); err != nil {
		t.Skip("avahi-browse not installed")
	}
	b, err := newBuiltin()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	name, err := b.Register(ctx, Service{Name: "air-hole it", Port: 18799, TXT: []string{"rp=ipp/print", "ty=air-hole it"}})
	if err != nil {
		t.Fatal(err)
	}
	browse := func(args ...string) string {
		out, _ := exec.Command("timeout", append([]string{"10", "avahi-browse"}, args...)...).Output()
		return string(out)
	}
	esc := strings.ReplaceAll(name, " ", `\032`)
	out := browse("-rtp", "_ipp._tcp")
	found := false
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, ";")
		if len(f) >= 10 && f[0] == "=" && f[3] == esc {
			found = true
			if f[8] != "18799" || !strings.Contains(line, `"rp=ipp/print"`) || f[6] != b.Hostname() {
				t.Errorf("resolved wrongly: %s", line)
			}
		}
	}
	if !found {
		t.Fatalf("avahi-browse did not resolve %q:\n%s", name, out)
	}
	if out := browse("-tp", "_universal._sub._ipp._tcp"); !strings.Contains(out, esc) {
		t.Errorf("subtype browse misses %q:\n%s", name, out)
	}

	b.Close()
	time.Sleep(1500 * time.Millisecond) // Avahi expires goodbyes after 1 s
	if out := browse("-tp", "_ipp._tcp"); strings.Contains(out, esc) {
		t.Errorf("still listed after goodbye:\n%s", out)
	}
}
