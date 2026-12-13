package ipp

import (
	"strconv"

	"github.com/OpenPrinting/goipp"

	"github.com/rarugitu/air-hole/internal/capability"
	"github.com/rarugitu/air-hole/internal/convert"
)

// ticket holds the job template values that shape the saved PDF. It is
// taken from Print-Job, or from Create-Job for a later Send-Document.
type ticket struct {
	// Width, Height are the media size in hundredths of mm; 0 = default.
	Width, Height int
	Scaling       string
	PageRanges    []convert.PageRange
}

// parseTicket reads media, media-col, print-scaling and page-ranges from
// the job attributes (and, for Send-Document overrides, the operation
// attributes).
func parseTicket(groups ...goipp.Attributes) ticket {
	var t ticket
	for _, attrs := range groups {
		for _, a := range attrs {
			if len(a.Values) == 0 {
				continue
			}
			switch a.Name {
			case "media":
				if m, ok := capability.LookupMedia(a.Values[0].V.String()); ok {
					t.Width, t.Height = m.Width, m.Height
				}
			case "media-col":
				if col, ok := a.Values[0].V.(goipp.Collection); ok {
					if w, h, ok := mediaColSize(col); ok {
						t.Width, t.Height = w, h
					}
				}
			case "print-scaling":
				t.Scaling = a.Values[0].V.String()
			case "page-ranges":
				t.PageRanges = nil
				for _, v := range a.Values {
					if r, ok := v.V.(goipp.Range); ok && r.Lower >= 1 && r.Upper >= r.Lower {
						t.PageRanges = append(t.PageRanges, convert.PageRange{Lower: r.Lower, Upper: r.Upper})
					}
				}
			}
		}
	}
	return t
}

func mediaColSize(col goipp.Collection) (w, h int, ok bool) {
	for _, m := range col {
		if m.Name != "media-size" || len(m.Values) == 0 {
			continue
		}
		size, isCol := m.Values[0].V.(goipp.Collection)
		if !isCol {
			continue
		}
		for _, d := range size {
			if len(d.Values) == 0 {
				continue
			}
			n, err := strconv.Atoi(d.Values[0].V.String())
			if err != nil {
				continue
			}
			switch d.Name {
			case "x-dimension":
				w = n
			case "y-dimension":
				h = n
			}
		}
	}
	return w, h, w > 0 && h > 0
}

// pageSizePoints is the ticket's media size in PDF points, falling back to
// the printer's default paper.
func (t ticket) pageSizePoints(defaultPaper string) (float64, float64) {
	w, h := t.Width, t.Height
	if w <= 0 || h <= 0 {
		m, _ := capability.LookupMedia(defaultPaper)
		w, h = m.Width, m.Height
	}
	return float64(w) * 72 / 2540, float64(h) * 72 / 2540
}

func (s *Server) setTicket(id int, t ticket) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tickets == nil {
		s.tickets = map[int]ticket{}
	}
	s.tickets[id] = t
}

// takeTicket returns and forgets a job's ticket.
func (s *Server) takeTicket(id int) ticket {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tickets[id]
	delete(s.tickets, id)
	return t
}
