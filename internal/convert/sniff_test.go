package convert

import (
	"strings"
	"testing"
)

func TestSniff(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"%PDF-1.7\n", PDF},
		{"\n\n  %PDF-1.4", PDF},
		{strings.Repeat(" ", 1100) + "%PDF-1.4", ""},
		{"UNIRAST\x00", URF},
		{"RaS2PwgRaster", PWGRaster},
		{"\xff\xd8\xff\xe0JFIF", JPEG},
		{"GIF89a", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := Sniff([]byte(c.in)); got != c.want {
			t.Errorf("Sniff(%q) = %q, want %q", c.in[:min(len(c.in), 20)], got, c.want)
		}
	}
}
