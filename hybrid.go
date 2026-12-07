package pdf

import (
	"fmt"
	"io"
)

// Hybrid-reference files (ISO 32000-1 §7.5.8.4): a classic xref section whose trailer has /XRefStm
// pointing at a cross-reference stream that lists further objects — typically members of object
// streams, invisible to pre-1.5 readers. The rules are those of the e-ID validator
// (gerege-systems/ca-eidmongolia-mn docs/specs/hybrid-xref.md), so that a signer using this library
// never signs a file the validator reads differently:
//
//   - R1: /XRefStm is a positive integer inside the file, not the section's own offset; after white
//     space it starts with a digit ("N G obj"), is not the start of the section, of another section or
//     of another /XRefStm, and is a /Type /XRef stream (/W of 3 widths 0…7, a non-zero row, /Index
//     pairs, the data ends exactly, no number twice, types 0/1/2). Its dictionary has no key other
//     than hybridStreamKeys: readers differ on whether the stream's own /Prev (or /XRefStm) is followed.
//   - R2: a number in use in both the table and the stream with different entries is an error.
//   - R3: in use in the table → the table's entry; free or absent in the table and in use in the
//     stream → the stream's entry. A table 'n' row or stream type 1 entry at offset 0 is free.
//   - R4: a number absent from the table and free in the stream, while an older section has it in use
//     (and no newer section lists it), is an error: readers that skip the stream's free entries would
//     read the older object.

// hybridStreamKeys — the keys a /XRefStm stream dictionary may have (R1).
var hybridStreamKeys = map[name]bool{
	"Type": true, "Size": true, "W": true, "Index": true, "Length": true, "Filter": true, "DecodeParms": true,
}

// xrefSection — one classic section of the chain.
type xrefSection struct {
	off, start int64
	rows       []xrefRow
	stmUsed    map[int]xref // R3: in use in the stream, not in use in the table
	stmFree    map[int]bool // R4: absent from the table, free in the stream
	local      []xref       // the rows applied alone (index)
	listed     map[int]bool // numbers with a row (index)
}

func (s *xrefSection) index() {
	if s.listed != nil {
		return
	}
	s.local = applyXrefRows(nil, s.rows, nil)
	s.listed = map[int]bool{}
	for _, row := range s.rows {
		s.listed[row.num] = true
	}
}

// tableInUse — num has an 'n' row with a non-zero offset in this section.
func (s *xrefSection) tableInUse(num int) bool {
	s.index()
	return num < len(s.local) && s.local[num].offset > 0
}

// lists — this section has an entry for num (a row, or a /XRefStm entry it keeps).
func (s *xrefSection) lists(num int) bool {
	s.index()
	_, used := s.stmUsed[num]
	return s.listed[num] || used || s.stmFree[num]
}

func (s *xrefSection) inUse(num int) bool {
	_, used := s.stmUsed[num]
	return used || s.tableInUse(num)
}

// hybridChain collects the sections of a classic chain, newest first.
type hybridChain struct {
	r         *Reader
	secs      []*xrefSection
	stmStarts map[int64]bool // /XRefStm object starts
	free      bool           // some section has stmFree entries
}

func (h *hybridChain) section(off int64, b *buffer) (*xrefSection, error) {
	rows, err := readXrefTableData(b)
	if err != nil {
		return nil, fmt.Errorf("malformed PDF: %v", err)
	}
	s := &xrefSection{off: off, start: -1, rows: rows}
	h.secs = append(h.secs, s)
	// Only after a /XRefStm (a file without one keeps the reader's earlier behaviour exactly).
	if len(h.stmStarts) > 0 && (h.stmStarts[off] || h.stmStarts[h.startOf(s)]) {
		return nil, fmt.Errorf("malformed PDF: xref section at a /XRefStm stream %d", off)
	}
	return s, nil
}

// startOf — s's offset after white space (computed once).
func (h *hybridChain) startOf(s *xrefSection) int64 {
	if s.start < 0 {
		s.start = h.r.gapEnd(s.off)
	}
	return s.start
}

// hybrid merges the /XRefStm stream of s's trailer into s (R1–R3).
func (h *hybridChain) hybrid(s *xrefSection, trailer dict) error {
	x, has := trailer["XRefStm"]
	if !has {
		return nil
	}
	off, ok := x.(int64)
	if !ok || off <= 0 || off >= h.r.end || off == s.off {
		return fmt.Errorf("malformed PDF: /XRefStm %v out of range", objfmt(x))
	}
	start := h.r.gapEnd(off)
	c, ok := h.r.byteAt(start)
	shared := h.stmStarts[start]
	for _, o := range h.secs {
		shared = shared || start == o.off || start == h.startOf(o)
	}
	if !ok || c < '0' || c > '9' || shared {
		return fmt.Errorf("malformed PDF: /XRefStm %d does not start a separate object", off)
	}
	if h.stmStarts == nil {
		h.stmStarts = map[int64]bool{}
	}
	h.stmStarts[start] = true
	used, free, err := h.r.readHybridStream(start)
	if err != nil {
		return err
	}
	s.stmUsed, s.stmFree = map[int]xref{}, map[int]bool{}
	s.index()
	for num, e := range used {
		if s.tableInUse(num) {
			if s.local[num] != e {
				return fmt.Errorf("malformed PDF: object %d differs between the xref table and /XRefStm", num)
			}
			continue
		}
		s.stmUsed[num] = e
	}
	for num := range free {
		if !s.listed[num] {
			s.stmFree[num] = true
			h.free = true
		}
	}
	return nil
}

// merge applies the sections newest first (R3) after the R4 check.
func (h *hybridChain) merge() ([]xref, error) {
	if h.free {
		for i, s := range h.secs {
			for num := range s.stmFree {
				newer := false
				for _, n := range h.secs[:i] {
					if n.lists(num) {
						newer = true
						break
					}
				}
				if newer {
					continue
				}
				for _, o := range h.secs[i+1:] {
					if o.inUse(num) {
						return nil, fmt.Errorf("malformed PDF: /XRefStm frees object %d of an older section", num)
					}
				}
			}
		}
	}
	var table []xref
	var fixed map[int]bool
	for _, s := range h.secs {
		table = applyXrefRows(table, s.rows, fixed)
		if len(s.stmUsed) == 0 {
			continue
		}
		if fixed == nil {
			fixed = map[int]bool{}
		}
		for num, e := range s.stmUsed {
			for cap(table) <= num {
				table = append(table[:cap(table)], xref{})
			}
			if len(table) <= num {
				table = table[:num+1]
			}
			if table[num].offset == 0 && !fixed[num] {
				table[num], fixed[num] = e, true
			}
		}
	}
	return table, nil
}

func isGap(c byte) bool {
	return c == '\t' || c == '\n' || c == '\f' || c == '\r' || c == ' '
}

// gapEnd — the first position at or after off that is not white space (NUL excluded), or r.end.
func (r *Reader) gapEnd(off int64) int64 {
	var buf [64]byte
	for off < r.end {
		n, _ := r.f.ReadAt(buf[:], off)
		if n <= 0 {
			return r.end
		}
		if r.budget != nil && r.budget.charge(chargeRead, int64(n)) != nil {
			return r.end
		}
		for i := 0; i < n; i++ {
			if !isGap(buf[i]) {
				return off + int64(i)
			}
		}
		off += int64(n)
	}
	return r.end
}

func (r *Reader) byteAt(off int64) (byte, bool) {
	if off < 0 || off >= r.end {
		return 0, false
	}
	var buf [1]byte
	if n, _ := r.f.ReadAt(buf[:], off); n != 1 {
		return 0, false
	}
	return buf[0], true
}

// readHybridStream reads the cross-reference stream object at start (R1): the in-use entries and the
// free numbers.
func (r *Reader) readHybridStream(start int64) (used map[int]xref, free map[int]bool, err error) {
	defer func() {
		if p := recover(); p != nil {
			e, ok := p.(error)
			if !ok {
				panic(p)
			}
			used, free, err = nil, nil, fmt.Errorf("malformed PDF: /XRefStm: %v", e)
		}
	}()
	bad := func(format string, args ...interface{}) (map[int]xref, map[int]bool, error) {
		return nil, nil, fmt.Errorf("malformed PDF: /XRefStm: "+format, args...)
	}
	b := r.newBuffer(io.NewSectionReader(r.f, start, r.end-start), start)
	obj, ok := b.readObject().(objdef)
	if !ok {
		return bad("not an indirect object")
	}
	strm, ok := obj.obj.(stream)
	if !ok || strm.hdr["Type"] != name("XRef") {
		return bad("not a cross-reference stream")
	}
	for k := range strm.hdr {
		if !hybridStreamKeys[k] {
			return bad("key /%s in the stream dictionary", k)
		}
	}
	ww, ok := strm.hdr["W"].(array)
	if !ok || len(ww) != 3 {
		return bad("invalid W array")
	}
	var w [3]int
	for i, x := range ww {
		n, ok := x.(int64)
		if !ok || n < 0 || n > 7 {
			return bad("invalid W array")
		}
		w[i] = int(n)
	}
	size, ok := strm.hdr["Size"].(int64)
	if !ok || size < 0 || size > maxXrefEntries {
		return bad("invalid Size")
	}
	index := array{int64(0), size}
	if ix, has := strm.hdr["Index"]; has {
		if index, ok = ix.(array); !ok || len(index)%2 != 0 {
			return bad("invalid Index array")
		}
	}
	row := w[0] + w[1] + w[2]
	if row == 0 {
		return bad("invalid W array")
	}
	used, free = map[int]xref{}, map[int]bool{}
	data := Value{r, objptr{}, strm}.Reader()
	buf := make([]byte, row)
	entries := int64(0)
	for i := 0; i < len(index); i += 2 {
		first, ok1 := index[i].(int64)
		count, ok2 := index[i+1].(int64)
		if !ok1 || !ok2 || first < 0 || first >= maxXrefEntries || count < 0 {
			return bad("invalid Index array")
		}
		if entries += count; entries > maxXrefEntries {
			return bad("Index declares more than %d entries", maxXrefEntries)
		}
		for j := int64(0); j < count; j++ {
			if _, err := io.ReadFull(data, buf); err != nil {
				return bad("reading data: %v", err)
			}
			num := first + j
			if num >= maxXrefEntries {
				return bad("object number %d out of range", num)
			}
			x := int(num)
			if _, dup := used[x]; dup || free[x] {
				return bad("object %d listed twice", x)
			}
			kind := 1
			if w[0] > 0 {
				kind = decodeInt(buf[:w[0]])
			}
			f2 := decodeInt(buf[w[0] : w[0]+w[1]])
			f3 := decodeInt(buf[w[0]+w[1]:])
			switch kind {
			case 0:
				free[x] = true
			case 1:
				if f2 == 0 {
					free[x] = true
				} else {
					used[x] = xref{ptr: objptr{uint32(x), uint16(f3)}, offset: int64(f2)}
				}
			case 2:
				used[x] = xref{ptr: objptr{uint32(x), 0}, inStream: true, stream: objptr{uint32(f2), 0}, offset: int64(f3)}
			default:
				return bad("object %d has entry type %d", x, kind)
			}
		}
	}
	var one [1]byte
	if _, err := io.ReadFull(data, one[:]); err != io.EOF {
		return bad("data longer than its Index")
	}
	return used, free, nil
}
