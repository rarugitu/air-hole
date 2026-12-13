package output

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzSanitizeJobName(f *testing.F) {
	for _, s := range []string{"Boarding pass", "../../x", "a/b\\c", ".hidden", "ż" + strings.Repeat("x", 100)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		out := SanitizeJobName(in)
		if out == "" || len(out) > maxNameBytes || !utf8.ValidString(out) ||
			strings.ContainsAny(out, "/\\:*?\"<>|") || strings.HasPrefix(out, ".") || strings.HasPrefix(out, "-") {
			t.Fatalf("SanitizeJobName(%q) = %q", in, out)
		}
	})
}
