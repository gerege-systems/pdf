package pdf

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/ioutil"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// testDoc builds a PDF: plain objects (id → body written between "id 0 obj" and "endobj"),
// objects stored in object streams (id → container id) and a cross-reference stream.
type testDoc struct {
	plain map[int]string
	inStm map[int]int
	root  int
}

func (d testDoc) bytes() []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	b.WriteString(padComment)
	ids := []int{}
	for id := range d.plain {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	offs := map[int]int{}
	maxID := 0
	for _, id := range ids {
		offs[id] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", id, d.plain[id])
		if id > maxID {
			maxID = id
		}
	}
	for id := range d.inStm {
		if id > maxID {
			maxID = id
		}
	}
	xid := maxID + 1
	offs[xid] = b.Len()
	var x bytes.Buffer
	for id := 0; id <= xid; id++ {
		switch {
		case id == 0:
			x.Write([]byte{0, 0, 0, 0, 0, 0xff, 0xff})
		case d.inStm[id] != 0:
			x.WriteByte(2)
			binary.Write(&x, binary.BigEndian, uint32(d.inStm[id]))
			binary.Write(&x, binary.BigEndian, uint16(0))
		case offs[id] != 0:
			x.WriteByte(1)
			binary.Write(&x, binary.BigEndian, uint32(offs[id]))
			binary.Write(&x, binary.BigEndian, uint16(0))
		default:
			x.Write([]byte{0, 0, 0, 0, 0, 0, 0})
		}
	}
	root := d.root
	if root == 0 {
		root = 1
	}
	fmt.Fprintf(&b, "%d 0 obj\n<< /Type /XRef /Size %d /W [1 4 2] /Root %d 0 R /Length %d >>\nstream\n", xid, xid+1, root, x.Len())
	b.Write(x.Bytes())
	fmt.Fprintf(&b, "\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", offs[xid])
	return b.Bytes()
}

// padComment keeps test documents above the 400 bytes the %%EOF search needs.
var padComment = "%" + strings.Repeat("-", 400) + "\n"

// xrefTablePDF is a one-object document with a classic xref table whose subsection is sub.
func xrefTablePDF(sub string) string {
	head := "%PDF-1.4\n" + padComment + "1 0 obj\n<< >>\nendobj\n"
	return fmt.Sprintf("%sxref\n%s\n%010d 00000 n \ntrailer\n<< /Size 1 >>\nstartxref\n%d\n%%%%EOF\n", head, sub, len("%PDF-1.4\n"+padComment), len(head))
}

func deflate(data []byte) []byte {
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	zw.Write(data)
	zw.Close()
	return z.Bytes()
}

// flateStream is a stream object body: dict entries, /Filter /FlateDecode, /Length.
func flateStream(entries string, data []byte) string {
	z := deflate(data)
	return fmt.Sprintf("<< %s /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", entries, len(z), z)
}

// objStmBody is an object stream holding objects ids[i] = bodies[i].
func objStmBody(ids []int, bodies []string, extra string) string {
	var hdr, data strings.Builder
	for i, id := range ids {
		fmt.Fprintf(&hdr, "%d %d ", id, data.Len())
		data.WriteString(bodies[i])
		data.WriteString(" ")
	}
	return flateStream(fmt.Sprintf("/Type /ObjStm /N %d /First %d %s", len(ids), hdr.Len(), extra), []byte(hdr.String()+data.String()))
}

func openOpts(t testing.TB, doc []byte, opts *Options) *Reader {
	t.Helper()
	r, err := NewReaderOptions(bytes.NewReader(doc), int64(len(doc)), opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// outcome resolves id and describes the result, or reports that it panicked. Panic messages
// are not compared: v0.1.4 failed some malformed offsets with a runtime error.
func outcome(r *Reader, id uint32) (s string) {
	defer func() {
		if p := recover(); p != nil {
			s = "panic"
		}
	}()
	v := r.Resolve(objptr{}, objptr{id, 0})
	s = v.String()
	if v.Kind() == Stream {
		data, err := ioutil.ReadAll(v.Reader())
		s += fmt.Sprintf(" data=%q err=%v", data, err)
	}
	return s
}

// rawObjStmPDF: object stream 2 holding raw decoded data (header + objects) with the given /N,
// /First; objects 1, 3, 4, 5 are listed in the xref as members of 2.
func rawObjStmPDF(data []byte, n, first int, compressed []byte) []byte {
	return rawObjStmPDFParms(data, n, first, compressed, "")
}

// rawObjStmPDFParms: as rawObjStmPDF with /DecodeParms parms (compressed must then be given).
func rawObjStmPDFParms(data []byte, n, first int, compressed []byte, parms string) []byte {
	if compressed == nil {
		compressed = deflate(data)
	}
	if parms != "" {
		parms = "/DecodeParms " + parms
	}
	body := fmt.Sprintf("<< /Type /ObjStm /N %d /First %d /Filter /FlateDecode %s /Length %d >>\nstream\n%s\nendstream", n, first, parms, len(compressed), compressed)
	return testDoc{plain: map[int]string{2: body}, inStm: map[int]int{1: 2, 3: 2, 4: 2, 5: 2}}.bytes()
}

// TestObjStmCacheMatchesUncached: every member lookup answers as v0.1.4 did (the uncached
// path is its code), including on malformed object streams.
func TestObjStmCacheMatchesUncached(t *testing.T) {
	long := strings.Repeat("0 0 ", 3000) // a header longer than two 4 KiB buffer loads
	full := []byte("1 0 3 5 4 12 ")
	full = append(full, []byte("<</A 1>> [1 2] (str) ")...)
	truncated := deflate(full)
	truncated = truncated[:len(truncated)-6]
	// PNG-Up rows of 5 columns; the last row is cut short, and a variant has a bad row tag.
	predData := []byte("1 0 3 4 [7] [8] 9")
	predShort := deflate(pngUpRaw(predData, 5, -1))
	predBadTag := deflate(pngUpRaw(predData, 5, 1))
	cases := []struct {
		name     string
		data     string
		n, first int
		z        []byte
		parms    string
	}{
		{"well formed", "1 0 3 11 4 19 << /A 1 >> [1 2 3] (text)", 3, 14, nil, ""},
		{"duplicate number: first pair wins", "1 0 1 6 3 12 [1] [2] [3]", 3, 13, nil, ""},
		{"non-integer offset reads 0", "1 2.5 3 x 4 7 [1] [2] [3]", 3, 12, nil, ""},
		{"offset past the end", "1 0 3 999 [1]", 2, 10, nil, ""},
		{"negative offset", "1 0 3 -20 [1] [2]", 2, 10, nil, ""},
		{"offset back into the header", "1 0 3 -9 [1] [2]", 2, 10, nil, ""},
		{"N overstates the pairs", "1 0 3 4 [1] [2]", 50, 8, nil, ""},
		{"N understates the pairs", "1 0 3 4 [1] [2]", 1, 8, nil, ""},
		{"bad token after the first pair", "1 0 ) 3 4 [1] [2]", 3, 10, nil, ""},
		{"stream member", "1 0 << /Length 3 >> stream\nabc\nendstream", 1, 4, nil, ""},
		{"member is a reference", "1 0 3 6 5 0 R 7", 2, 8, nil, ""},
		{"data ends in the header", "1 0 3", 2, 3, nil, ""},
		{"header ends the data", "1 0 3 0", 2, 6, nil, ""},
		{"truncated zlib", string(full), 3, 13, truncated, ""},
		{"long header, backward offset", long + "1 -12000 3 0 [7]", 3002, len(long) + 13, nil, ""},
		{"long header, forward offset", long + "1 0 3 4 [7] [8]", 3002, len(long) + 8, nil, ""},
		{"predictor, short last row", "", 2, 8, predShort, "<< /Predictor 12 /Columns 5 >>"},
		{"predictor, bad row tag", "", 2, 8, predBadTag, "<< /Predictor 12 /Columns 5 >>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := rawObjStmPDFParms([]byte(tc.data), tc.n, tc.first, tc.z, tc.parms)
			cached := openOpts(t, doc, nil)
			uncached := openOpts(t, doc, &Options{MaxObjStmCache: -1})
			for _, id := range []uint32{1, 3, 4, 5, 3, 1} {
				if got, want := outcome(cached, id), outcome(uncached, id); got != want {
					t.Errorf("object %d: cached %s, v0.1.4 %s", id, got, want)
				}
			}
		})
	}
	// Positive controls: the comparison above must not pass only because both sides fail.
	for _, c := range []struct {
		data     string
		n, first int
		z        []byte
		parms    string
		want     map[uint32]string
	}{
		{"1 0 3 11 4 19 << /A 1 >> [1 2 3] (text)", 3, 14, nil, "", map[uint32]string{1: "<</A 1>>", 3: "[1 2 3]", 4: `"text"`}},
		{long + "1 0 3 4 [7] [8]", 3002, len(long) + 8, nil, "", map[uint32]string{1: "[7]", 3: "[8]"}},
		{"", 2, 8, predShort, "<< /Predictor 12 /Columns 5 >>", map[uint32]string{1: "[7]", 3: "[8]"}},
	} {
		r := openOpts(t, rawObjStmPDFParms([]byte(c.data), c.n, c.first, c.z, c.parms), nil)
		for id, want := range c.want {
			if got := outcome(r, id); got != want {
				t.Errorf("%.20q… object %d: %s, want %s", c.data, id, got, want)
			}
		}
	}
}

// pngUpRaw encodes data as PNG-Up rows of cols bytes; the last row may be short. badRow ≥ 0
// gives that row a tag other than 2.
func pngUpRaw(data []byte, cols, badRow int) []byte {
	var out []byte
	prev := make([]byte, cols)
	for row := 0; len(data) > 0; row++ {
		n := cols
		if n > len(data) {
			n = len(data)
		}
		tag := byte(2)
		if row == badRow {
			tag = 1
		}
		out = append(out, tag)
		for i := 0; i < n; i++ {
			out = append(out, data[i]-prev[i])
		}
		copy(prev, data[:n])
		data = data[n:]
	}
	return out
}

func FuzzObjStmCacheMatchesUncached(f *testing.F) {
	f.Add([]byte("1 0 3 9 4 16 << /A 1 >> [1 2 3] (text)"), 3, 13, 0)
	f.Add([]byte("1 0 3 -9 [1] [2]"), 2, 10, 0)
	f.Add([]byte("1 0 ) 3 4 [1] [2]"), 3, 10, 0)
	f.Add([]byte("1 0 << /Length 3 >> stream\nabc\nendstream"), 1, 4, 0)
	f.Add([]byte("1 0 3 4 [7] [8] 9"), 2, 8, 5)
	f.Fuzz(func(t *testing.T, data []byte, n, first, cols int) {
		if len(data) > 1<<16 || n < -1 || n > 1<<12 {
			return
		}
		doc := rawObjStmPDF(data, n, first, nil)
		if cols > 0 && cols <= 64 { // PNG-Up rows; a short last row, and a bad tag when cols is odd
			bad := -1
			if cols%2 == 1 {
				bad = len(data) / cols / 2
			}
			doc = rawObjStmPDFParms(nil, n, first, deflate(pngUpRaw(data, cols, bad)), fmt.Sprintf("<< /Predictor 12 /Columns %d >>", cols))
		}
		cached, err := NewReaderOptions(bytes.NewReader(doc), int64(len(doc)), nil)
		if err != nil {
			return
		}
		uncached := openOpts(t, doc, &Options{MaxObjStmCache: -1})
		for _, id := range []uint32{1, 3, 4, 5, 1} {
			if got, want := outcome(cached, id), outcome(uncached, id); got != want {
				t.Fatalf("object %d: cached %s, v0.1.4 %s", id, got, want)
			}
		}
	})
}

// manyMembers is an object stream 2 with members 3…n+2 (each a small dictionary) and an
// array 1 referencing them all.
func manyMembers(n int) []byte {
	ids := make([]int, n)
	bodies := make([]string, n)
	refs := make([]string, n)
	for i := range ids {
		ids[i] = i + 3
		bodies[i] = fmt.Sprintf("<< /Type /Annot /N %d >>", i)
		refs[i] = fmt.Sprintf("%d 0 R", i+3)
	}
	inStm := map[int]int{}
	for _, id := range ids {
		inStm[id] = 2
	}
	return testDoc{plain: map[int]string{1: "[" + strings.Join(refs, " ") + "]", 2: objStmBody(ids, bodies, "")}, inStm: inStm}.bytes()
}

// TestObjStmDecodedOnce: a pass over every member decodes the object stream once, not once
// per member (v0.1.4: quadratic in the members).
func TestObjStmDecodedOnce(t *testing.T) {
	const n = 400
	doc := manyMembers(n)
	pass := func(opts *Options) int64 {
		r := openOpts(t, doc, opts)
		base := opts.Budget.Decoded() // the xref table
		arr := r.Resolve(objptr{}, objptr{1, 0})
		for i := 0; i < arr.Len(); i++ {
			if got := arr.Index(i).Key("N").Int64(); got != int64(i) {
				t.Fatalf("member %d: /N %d", i, got)
			}
		}
		return opts.Budget.Decoded() - base
	}
	once := pass(&Options{Budget: &Budget{}})
	again := pass(&Options{Budget: &Budget{}, MaxObjStmCache: -1})
	r := openOpts(t, doc, nil)
	size := r.Resolve(objptr{}, objptr{2, 0})
	data, _ := ioutil.ReadAll(size.Reader())
	if once > int64(len(data))+int64(len(data))/2 {
		t.Errorf("cached pass decoded %d bytes; the object stream is %d", once, len(data))
	}
	if again < 50*once {
		t.Errorf("uncached pass decoded %d bytes, cached %d: expected the quadratic v0.1.4 cost", again, once)
	}
}

// TestObjStmTooBigForCache: an object stream larger than what is left of the cache is decoded
// per lookup, with the same results.
func TestObjStmTooBigForCache(t *testing.T) {
	doc := manyMembers(100)
	small := openOpts(t, doc, &Options{MaxObjStmCache: 64})
	plain := openOpts(t, doc, &Options{MaxObjStmCache: -1})
	for id := uint32(3); id < 103; id++ {
		if got, want := outcome(small, id), outcome(plain, id); got != want {
			t.Fatalf("object %d: %s, want %s", id, got, want)
		}
	}
}

// resolvePanic resolves id under a small stack so that unbounded recursion fails fast as a
// fatal error rather than passing slowly, and returns the panic value.
func resolvePanic(t *testing.T, doc []byte, id uint32) (p interface{}) {
	t.Helper()
	defer debug.SetMaxStack(debug.SetMaxStack(32 << 20))
	r := openOpts(t, doc, nil)
	done := make(chan interface{}, 1)
	go func() {
		defer func() { done <- recover() }()
		v := r.Resolve(objptr{}, objptr{id, 0})
		if v.Kind() == Stream {
			ioutil.ReadAll(v.Reader())
		}
	}()
	select {
	case p = <-done:
		return p
	case <-time.After(20 * time.Second):
		t.Fatal("lookup did not return")
		return nil
	}
}

// TestReferenceCyclesPanic: references that lead back into their own resolution (v0.1.4:
// endless recursion, a fatal stack overflow) are a parse error.
func TestReferenceCyclesPanic(t *testing.T) {
	stm := func(extra string, members ...string) string {
		ids := []int{}
		for i := range members {
			ids = append(ids, i+3)
		}
		return objStmBody(ids, members, extra)
	}
	for name, doc := range map[string]testDoc{
		"own /Length in the stream": {plain: map[int]string{1: "[3 0 R]", 2: strings.Replace(stm("", "7", "<< >>"), "/Length", "/Length 4 0 R /Dummy", 1)},
			inStm: map[int]int{3: 2, 4: 2}},
		"own /Filter in the stream": {plain: map[int]string{2: strings.Replace(stm("", "7", "/FlateDecode"), "/Filter /FlateDecode", "/Filter 4 0 R", 1)},
			inStm: map[int]int{3: 2, 4: 2}},
		"own /DecodeParms in the stream": {plain: map[int]string{2: stm("/DecodeParms 4 0 R", "7", "<< /Predictor 12 /Columns 4 >>")},
			inStm: map[int]int{3: 2, 4: 2}},
		"container inside itself": {plain: map[int]string{9: "1"},
			inStm: map[int]int{3: 2, 2: 2}},
		"two containers through /Length": {plain: map[int]string{
			2: strings.Replace(stm("", "7", "8"), "/Length", "/Length 5 0 R /Dummy", 1),
			6: strings.Replace(objStmBody([]int{4, 5}, []string{"1", "2"}, ""), "/Length", "/Length 3 0 R /Dummy", 1)},
			inStm: map[int]int{3: 2, 4: 6, 5: 6}},
	} {
		t.Run(name, func(t *testing.T) {
			p := resolvePanic(t, doc.bytes(), 3)
			if err, ok := p.(error); !ok || !strings.Contains(err.Error(), "reference cycle") {
				t.Fatalf("got %v, want the reference cycle error", p)
			}
		})
	}
}

// TestIndirectStreamParametersResolve: indirect /Length and stream parameters that do not
// loop resolve as before (positive controls for the cycle guard).
func TestIndirectStreamParametersResolve(t *testing.T) {
	member := objStmBody([]int{3, 4}, []string{"<< /Ok true >>", "9"}, "")
	z := deflate([]byte("3 0 4 15 << /Ok true >> 9 "))
	viaPlain := fmt.Sprintf("<< /Type /ObjStm /N 2 /First 9 /Filter 7 0 R /Length 8 0 R >>\nstream\n%s\nendstream", z)
	for name, doc := range map[string]testDoc{
		"direct":                {plain: map[int]string{2: member}, inStm: map[int]int{3: 2, 4: 2}},
		"plain /Length /Filter": {plain: map[int]string{2: viaPlain, 7: "/FlateDecode", 8: fmt.Sprint(len(z))}, inStm: map[int]int{3: 2, 4: 2}},
	} {
		t.Run(name, func(t *testing.T) {
			r := openOpts(t, doc.bytes(), nil)
			if !r.Resolve(objptr{}, objptr{3, 0}).Key("Ok").Bool() {
				t.Fatal("member not resolved")
			}
		})
	}
	// /Length of container 2 stored in container 6, which is plain: no cycle.
	z6 := deflate([]byte("5 0 " + fmt.Sprint(len(z)) + " "))
	c6 := fmt.Sprintf("<< /Type /ObjStm /N 1 /First 4 /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(z6), z6)
	c2 := fmt.Sprintf("<< /Type /ObjStm /N 2 /First 9 /Filter /FlateDecode /Length 5 0 R >>\nstream\n%s\nendstream", z)
	r := openOpts(t, testDoc{plain: map[int]string{2: c2, 6: c6}, inStm: map[int]int{3: 2, 4: 2, 5: 6}}.bytes(), nil)
	if !r.Resolve(objptr{}, objptr{3, 0}).Key("Ok").Bool() {
		t.Fatal("member whose container's /Length is in another object stream not resolved")
	}
}

// pngUp encodes rows with the PNG Up predictor (/Predictor 12).
func pngUp(rows [][]byte) []byte {
	var out []byte
	prev := make([]byte, len(rows[0]))
	for _, row := range rows {
		out = append(out, 2)
		for i := range row {
			out = append(out, row[i]-prev[i])
		}
		prev = row
	}
	return out
}

// TestPredictorBounds: predictor parameters that would allocate unbounded rows are rejected;
// rows within the bounds decode as before.
func TestPredictorBounds(t *testing.T) {
	rows := [][]byte{{1, 2, 3, 4}, {5, 6, 7, 8}, {5, 6, 7, 9}}
	enc := deflate(pngUp(rows))
	streamDoc := func(parms string) []byte {
		body := fmt.Sprintf("<< /Filter /FlateDecode /DecodeParms << %s >> /Length %d >>\nstream\n%s\nendstream", parms, len(enc), enc)
		return testDoc{plain: map[int]string{1: body}}.bytes()
	}
	read := func(parms string) (data []byte, p interface{}) {
		defer func() { p = recover() }()
		r := openOpts(t, streamDoc(parms), nil)
		data, _ = ioutil.ReadAll(r.Resolve(objptr{}, objptr{1, 0}).Reader())
		return data, nil
	}
	for _, parms := range []string{
		"/Predictor 12 /Columns 4",
		"/Predictor 12 /Columns 4 /Colors 1 /BitsPerComponent 8",
		"/Predictor 12 /Columns 4 /Colors 32 /BitsPerComponent 16",
	} {
		data, p := read(parms)
		if p != nil || !bytes.Equal(data, []byte{1, 2, 3, 4, 5, 6, 7, 8, 5, 6, 7, 9}) {
			t.Errorf("%s: %v %v", parms, data, p)
		}
	}
	if _, p := read("/Predictor 12 /Columns 1048576"); p != nil {
		t.Errorf("/Columns 2^20 rejected: %v", p)
	}
	for _, parms := range []string{
		"/Predictor 12 /Columns 1000000000",
		"/Predictor 12 /Columns 1048577",
		"/Predictor 12 /Columns -1",
		"/Predictor 12 /Columns 4 /Colors 0",
		"/Predictor 12 /Columns 4 /Colors 33",
		"/Predictor 12 /Columns 4 /Colors 1.5",
		"/Predictor 12 /Columns 4 /BitsPerComponent 3",
		"/Predictor 12 /Columns 1048576 /Colors 32 /BitsPerComponent 16",
	} {
		if _, p := read(parms); p == nil {
			t.Errorf("%s accepted", parms)
		}
	}
}

// TestXrefBounds: cross-reference data declaring absurd sizes is an error, not an
// out-of-memory.
func TestXrefBounds(t *testing.T) {
	doc := string(testDoc{plain: map[int]string{1: "<< >>"}}.bytes())
	for name, bad := range map[string]string{
		"Size":         strings.Replace(doc, "/Size 3", "/Size 4000000000", 1),
		"W":            strings.Replace(doc, "/W [1 4 2]", "/W [1 4000000000 2]", 1),
		"Index":        strings.Replace(doc, "/Size 3", "/Size 3 /Index [4000000000 3]", 1),
		"negative W":   strings.Replace(doc, "/W [1 4 2]", "/W [1 -4 2]", 1),
		"zero W":       strings.Replace(doc, "/W [1 4 2]", "/W [0 0 0]", 1),
		"Index total":  strings.Replace(doc, "/Size 3", "/Size 3 /Index [0 8000000 0 8000000]", 1),
		"xref table":   xrefTablePDF("4000000000 1"),
		"xref table 2": xrefTablePDF("8388608 1"),
	} {
		t.Run(name, func(t *testing.T) {
			if bad == doc {
				t.Fatal("test document not modified")
			}
			func() {
				defer func() { recover() }()
				if _, err := NewReader(strings.NewReader(bad), int64(len(bad))); err == nil {
					t.Error("accepted")
				}
			}()
		})
	}
	for _, good := range []string{doc, xrefTablePDF("0 1")} {
		if _, err := NewReader(strings.NewReader(good), int64(len(good))); err != nil {
			t.Fatalf("well-formed document: %v", err)
		}
	}
}

func isBudgetPanic(f func()) (be *BudgetError) {
	defer func() {
		p := recover()
		be, _ = p.(*BudgetError)
	}()
	f()
	return nil
}

// TestBudget: past a limit, lookups panic with *BudgetError, stream reads return it, the
// Budget stays exceeded, and opening returns it as an error.
func TestBudget(t *testing.T) {
	doc := manyMembers(400)

	t.Run("decoded", func(t *testing.T) {
		b := &Budget{MaxDecoded: 64 << 10} // the xref table takes ~13 KB of it
		r := openOpts(t, doc, &Options{Budget: b, MaxObjStmCache: -1})
		arr := r.Resolve(objptr{}, objptr{1, 0})
		be := isBudgetPanic(func() {
			for i := 0; i < arr.Len(); i++ {
				arr.Index(i)
			}
		})
		if be == nil || be.Resource != "decoded" || !errors.Is(b.Err(), ErrBudgetExceeded) {
			t.Fatalf("got %v, Err %v", be, b.Err())
		}
		if isBudgetPanic(func() { arr.Index(0) }) == nil {
			t.Fatal("lookup after the budget was exceeded did not fail")
		}
	})

	t.Run("read", func(t *testing.T) {
		big := testDoc{plain: map[int]string{1: "[" + strings.Repeat("1 ", 1<<20) + "]"}}.bytes()
		b := &Budget{MaxRead: 256 << 10}
		r := openOpts(t, big, &Options{Budget: b})
		if be := isBudgetPanic(func() { r.Resolve(objptr{}, objptr{1, 0}) }); be == nil || be.Resource != "read" {
			t.Fatalf("got %v", be)
		}
		ok := openOpts(t, big, &Options{Budget: &Budget{MaxRead: 4 << 20}})
		if n := ok.Resolve(objptr{}, objptr{1, 0}).Len(); n != 1<<20 {
			t.Fatalf("array of %d", n)
		}
	})

	t.Run("stream read", func(t *testing.T) {
		bomb := testDoc{plain: map[int]string{1: flateStream("", make([]byte, 8<<20))}}.bytes()
		b := &Budget{MaxDecoded: 1 << 20}
		r := openOpts(t, bomb, &Options{Budget: b})
		n, err := io.Copy(ioutil.Discard, r.Resolve(objptr{}, objptr{1, 0}).Reader())
		if !errors.Is(err, ErrBudgetExceeded) || n > 2<<20 {
			t.Fatalf("copied %d, %v", n, err)
		}
	})

	t.Run("open", func(t *testing.T) {
		noEOF := append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte("x"), 1<<20)...)
		_, err := NewReaderOptions(bytes.NewReader(noEOF), int64(len(noEOF)), &Options{Budget: &Budget{MaxRead: 1 << 20}})
		if !errors.Is(err, ErrBudgetExceeded) {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("shared", func(t *testing.T) {
		b := &Budget{}
		for i := 0; i < 2; i++ {
			r := openOpts(t, doc, &Options{Budget: b})
			r.Resolve(objptr{}, objptr{3, 0})
		}
		one := &Budget{}
		openOpts(t, doc, &Options{Budget: one}).Resolve(objptr{}, objptr{3, 0})
		if b.Read() != 2*one.Read() || b.Decoded() != 2*one.Decoded() || one.Read() == 0 {
			t.Fatalf("shared %d/%d, one reader %d/%d", b.Read(), b.Decoded(), one.Read(), one.Decoded())
		}
	})

	t.Run("no limits: same results", func(t *testing.T) {
		withBudget := openOpts(t, doc, &Options{Budget: &Budget{}})
		plain := openOpts(t, doc, nil)
		for id := uint32(1); id < 404; id++ {
			if got, want := outcome(withBudget, id), outcome(plain, id); got != want {
				t.Fatalf("object %d: %s, want %s", id, got, want)
			}
		}
	})
}

// TestConcurrentLookups: one Reader (and its cache) used from several goroutines (go test -race).
func TestConcurrentLookups(t *testing.T) {
	doc := manyMembers(200)
	r := openOpts(t, doc, &Options{Budget: &Budget{}})
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			arr := r.Resolve(objptr{}, objptr{1, 0})
			for i := 0; i < arr.Len(); i++ {
				if arr.Index(i).Key("N").Int64() != int64(i) {
					t.Error("wrong member")
					return
				}
			}
		}()
	}
	wg.Wait()
}
