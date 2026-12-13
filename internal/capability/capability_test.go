package capability

import (
	"regexp"
	"strings"
	"testing"
)

func TestDefaultPaper(t *testing.T) {
	cases := []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{"LANG": "en_US.UTF-8"}, Letter},
		{map[string]string{"LANG": "pl_PL.UTF-8"}, A4},
		{map[string]string{"LANG": "en_US.UTF-8", "LC_PAPER": "de_DE.UTF-8"}, A4},
		{map[string]string{"LC_ALL": "fr_CA.UTF-8", "LANG": "en_GB.UTF-8"}, Letter},
		{map[string]string{"LANG": "C.UTF-8"}, A4},
		{map[string]string{}, A4},
	}
	for _, c := range cases {
		got := DefaultPaper(func(k string) string { return c.env[k] })
		if got != c.want {
			t.Errorf("DefaultPaper(%v) = %s, want %s", c.env, got, c.want)
		}
	}
}

func TestStableUUID(t *testing.T) {
	a := StableUUID("mbp", "air-hole @ mbp")
	if a != StableUUID("MBP", "air-hole @ mbp") {
		t.Error("UUID must not depend on host name case")
	}
	if a == StableUUID("mbp", "other") {
		t.Error("UUID must depend on the printer name")
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(a) {
		t.Errorf("not a v5 UUID: %s", a)
	}
}

func TestTXT(t *testing.T) {
	txt := TXT(TXTParams{Hostname: "mbp", AdminURL: "http://mbp.local:8631/", UUID: "u"})
	m := map[string]string{}
	for _, kv := range txt {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("bad TXT entry %q", kv)
		}
		if len(kv) > 255 {
			t.Errorf("TXT entry %q longer than 255 bytes", k)
		}
		m[k] = v
	}
	if m["pdl"] != "application/pdf,image/urf,image/pwg-raster,image/jpeg" {
		t.Errorf("pdl = %q", m["pdl"])
	}
	if m["rp"] != "ipp/print" || m["URF"] == "" || m["UUID"] != "u" {
		t.Errorf("unexpected TXT %v", m)
	}
}

func TestDefaultsAreSupported(t *testing.T) {
	for _, k := range []string{A4, Letter} {
		if _, ok := LookupMedia(k); !ok {
			t.Errorf("default %s not in MediaSupported", k)
		}
	}
}
