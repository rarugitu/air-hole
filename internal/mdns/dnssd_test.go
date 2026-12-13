package mdns

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseRegistered(t *testing.T) {
	cases := map[string]string{
		"20:38:12.123  Got a reply for service air-hole @ mbp._ipp._tcp.local.: Name now registered and active":         "air-hole @ mbp",
		"20:38:12.123  Got a reply for service air-hole\\032@\\032mbp._ipp._tcp.local.: Name now registered and active": "air-hole @ mbp",
		"20:38:12.123  Got a reply for service a\\.b (2)._ipp._tcp.local.: Name now registered and active":              "a.b (2)",
	}
	for line, want := range cases {
		got, ok := parseRegistered(line)
		if !ok || got != want {
			t.Errorf("parseRegistered(%q) = %q, %v; want %q", line, got, ok, want)
		}
	}
	if _, ok := parseRegistered("Registering Service x._ipp._tcp port 8631"); ok {
		t.Error("registration request line must not count as registered")
	}
}

// fakeDNSSD writes a stand-in for dns-sd that records its arguments, reports
// a renamed registration, then waits until it is killed.
func fakeDNSSD(t *testing.T) (marker string) {
	t.Helper()
	dir := t.TempDir()
	marker = filepath.Join(dir, "running")
	script := filepath.Join(dir, "dns-sd")
	body := `#!/bin/sh
echo "$@" > "` + marker + `"
trap 'rm -f "` + marker + `"; exit 0' TERM
echo "Registering Service $2"
echo "20:38:12.123  Got a reply for service air-hole @ test (2)._ipp._tcp.local.: Name now registered and active"
while :; do sleep 0.1; done
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	old := dnssdPath
	dnssdPath = script
	t.Cleanup(func() { dnssdPath = old })
	return marker
}

func TestDNSSDRegisterAndWithdraw(t *testing.T) {
	marker := fakeDNSSD(t)
	d, err := newDNSSD()
	if err != nil {
		t.Fatal(err)
	}
	name, err := d.Register(context.Background(), Service{Name: "air-hole @ test", Port: 8631, TXT: []string{"rp=ipp/print", "ty=air-hole PDF Printer"}})
	if err != nil {
		t.Fatal(err)
	}
	if name != "air-hole @ test (2)" {
		t.Errorf("registered name = %q", name)
	}
	args, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-R air-hole @ test _ipp._tcp,_universal local 8631", "ty=air-hole PDF Printer"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("dns-sd args %q missing %q", args, want)
		}
	}
	d.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("dns-sd was not stopped on Close")
}
