package convert

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSelectPages(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "testdata", "pdf", "valid.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		ranges []PageRange
		want   int
		err    error
	}{
		{[]PageRange{{2, 2}}, 1, nil},
		{[]PageRange{{1, 5}}, 2, nil},
		{[]PageRange{{1, 1}, {2, 2}}, 2, nil},
		{[]PageRange{{3, 9}}, 0, ErrNoPagesSelected},
	}
	for _, c := range cases {
		var out bytes.Buffer
		n, err := SelectPages(context.Background(), bytes.NewReader(src), &out, 2, c.ranges)
		if c.err != nil {
			if !errors.Is(err, c.err) {
				t.Errorf("%v: err = %v, want %v", c.ranges, err, c.err)
			}
			continue
		}
		if err != nil || n != c.want {
			t.Fatalf("%v: n=%d err=%v", c.ranges, n, err)
		}
		res, err := CheckPDF(context.Background(), bytes.NewReader(out.Bytes()))
		if err != nil || res.Pages != c.want {
			t.Errorf("%v: output pages=%d err=%v", c.ranges, res.Pages, err)
		}
	}
}
