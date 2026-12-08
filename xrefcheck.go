package pdf

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"io/ioutil"
	"strconv"
	"strings"
)

// The e-ID validator's cross-reference rules (gerege-systems/ca-eidmongolia-mn
// server/internal/validate/pdfobj.go at 365324d1: openView, section, hybrid, xrefStream and the
// parser they use; docs/specs/hybrid-xref.md R1–R4, R7, R8). The e-ID Go SDK signs through this
// library, so a document whose cross-reference the validator rejects must not open, and a hybrid
// document (classic trailer + /XRefStm, ISO 32000-1 §7.5.8.4) must be read exactly as the validator
// reads it. This file is a line-for-line port (types prefixed xc, Go 1.17 syntax) — keep it in step
// with the validator rather than editing the rules here.
//
// It runs on every file whose classic chain has /XRefStm, and on every file when
// Options.StrictXref is set. A hybrid file's object table is then the validator's (newest section
// wins, /XRefStm entries merged into their section).

const (
	xcMaxDepth      = 64
	xcMaxNodes      = 1000000
	xcMaxInflate    = 64 << 20
	xcMaxSections   = 128
	xcMaxObjectNumb = 1 << 23
)

var (
	errXcSyntax = errors.New("cross-reference rejected by the e-ID xref rules")
	errXcLimit  = errors.New("cross-reference check limit exceeded")
)

type (
	xcRef    struct{ num, gen int }
	xcName   string
	xcStr    string
	xcArr    []interface{}
	xcDict   map[string]interface{}
	xcStream struct {
		dict xcDict
		data []byte
	}
)

type xcBudget struct{ nodes, inflate int }

func (b *xcBudget) node() error {
	if b.nodes--; b.nodes < 0 {
		return errXcLimit
	}
	return nil
}

type xcParser struct {
	b      []byte
	pos    int
	budget *xcBudget
}

func xcIsSpace(c byte) bool {
	return c == 0 || c == '\t' || c == '\n' || c == '\f' || c == '\r' || c == ' '
}

func xcIsDelim(c byte) bool { return strings.IndexByte("()<>[]{}/%", c) >= 0 }

func xcIsGap(c byte) bool {
	return c == '\t' || c == '\n' || c == '\f' || c == '\r' || c == ' '
}

func xcAllGap(b []byte) bool {
	for _, c := range b {
		if !xcIsGap(c) {
			return false
		}
	}
	return true
}

func (p *xcParser) skipGap() {
	for p.pos < len(p.b) && xcIsGap(p.b[p.pos]) {
		p.pos++
	}
}

func (p *xcParser) skipSpace() {
	for p.pos < len(p.b) && xcIsSpace(p.b[p.pos]) {
		p.pos++
	}
}

func (p *xcParser) skip() {
	for p.pos < len(p.b) {
		switch c := p.b[p.pos]; {
		case xcIsSpace(c):
			p.pos++
		case c == '%':
			for p.pos < len(p.b) && p.b[p.pos] != '\n' && p.b[p.pos] != '\r' {
				p.pos++
			}
		default:
			return
		}
	}
}

func (p *xcParser) keyword(k string) bool {
	e := p.pos + len(k)
	if e > len(p.b) || string(p.b[p.pos:e]) != k {
		return false
	}
	if e < len(p.b) && !xcIsSpace(p.b[e]) && !xcIsDelim(p.b[e]) {
		return false
	}
	p.pos = e
	return true
}

func (p *xcParser) uint() (int64, bool) {
	s := p.pos
	for p.pos < len(p.b) && p.b[p.pos] >= '0' && p.b[p.pos] <= '9' {
		p.pos++
	}
	if p.pos == s || p.pos-s > 18 {
		p.pos = s
		return 0, false
	}
	n, _ := strconv.ParseInt(string(p.b[s:p.pos]), 10, 64)
	return n, true
}

func (p *xcParser) value(depth int) (interface{}, error) {
	if depth > xcMaxDepth {
		return nil, errXcSyntax
	}
	if err := p.budget.node(); err != nil {
		return nil, err
	}
	p.skip()
	if p.pos >= len(p.b) {
		return nil, errXcSyntax
	}
	switch c := p.b[p.pos]; {
	case c == '/':
		p.pos++
		return p.name()
	case c == '(':
		p.pos++
		return p.literal()
	case c == '[':
		p.pos++
		arr := xcArr{}
		for {
			p.skip()
			if p.pos < len(p.b) && p.b[p.pos] == ']' {
				p.pos++
				return arr, nil
			}
			v, err := p.value(depth + 1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
	case c == '<':
		if p.pos+1 < len(p.b) && p.b[p.pos+1] == '<' {
			p.pos += 2
			return p.dict(depth)
		}
		p.pos++
		return p.hex()
	case c >= '0' && c <= '9', c == '+', c == '-', c == '.':
		return p.number()
	case p.keyword("true"):
		return true, nil
	case p.keyword("false"):
		return false, nil
	case p.keyword("null"):
		return nil, nil
	}
	return nil, errXcSyntax
}

func (p *xcParser) dict(depth int) (interface{}, error) {
	d := xcDict{}
	for {
		p.skip()
		if p.pos+1 < len(p.b) && p.b[p.pos] == '>' && p.b[p.pos+1] == '>' {
			p.pos += 2
			for k, v := range d {
				if v == nil {
					delete(d, k)
				}
			}
			return d, nil
		}
		if p.pos >= len(p.b) || p.b[p.pos] != '/' {
			return nil, errXcSyntax
		}
		p.pos++
		k, err := p.name()
		if err != nil {
			return nil, err
		}
		key := string(k.(xcName))
		old, dup := d[key]
		v, err := p.value(depth + 1)
		if err != nil {
			return nil, err
		}
		if dup && !xcEqual(old, v) {
			return nil, errXcSyntax
		}
		d[key] = v
	}
}

func (p *xcParser) name() (interface{}, error) {
	var out []byte
	for p.pos < len(p.b) && !xcIsSpace(p.b[p.pos]) && !xcIsDelim(p.b[p.pos]) {
		c := p.b[p.pos]
		if c == '#' {
			if p.pos+2 >= len(p.b) {
				return nil, errXcSyntax
			}
			v, err := strconv.ParseUint(string(p.b[p.pos+1:p.pos+3]), 16, 8)
			if err != nil {
				return nil, errXcSyntax
			}
			c = byte(v)
			p.pos += 2
		}
		out = append(out, c)
		p.pos++
	}
	return xcName(out), nil
}

func (p *xcParser) literal() (interface{}, error) {
	var out []byte
	for depth := 1; ; p.pos++ {
		if p.pos >= len(p.b) {
			return nil, errXcSyntax
		}
		c := p.b[p.pos]
		switch c {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				p.pos++
				return xcStr(out), nil
			}
		case '\r':
			if p.pos+1 < len(p.b) && p.b[p.pos+1] == '\n' {
				p.pos++
			}
			c = '\n'
		case '\\':
			if p.pos++; p.pos >= len(p.b) {
				return nil, errXcSyntax
			}
			switch e := p.b[p.pos]; {
			case e == 'n':
				c = '\n'
			case e == 'r':
				c = '\r'
			case e == 't':
				c = '\t'
			case e == 'b':
				c = '\b'
			case e == 'f':
				c = '\f'
			case e == '\n':
				continue
			case e == '\r':
				if p.pos+1 < len(p.b) && p.b[p.pos+1] == '\n' {
					p.pos++
				}
				continue
			case e >= '0' && e <= '7':
				c = 0
				for i := 0; i < 3 && p.pos < len(p.b) && p.b[p.pos] >= '0' && p.b[p.pos] <= '7'; i++ {
					c = c<<3 | (p.b[p.pos] - '0')
					p.pos++
				}
				p.pos--
			default:
				c = e
			}
		}
		out = append(out, c)
	}
}

func (p *xcParser) hex() (interface{}, error) {
	var digits []byte
	for ; ; p.pos++ {
		if p.pos >= len(p.b) {
			return nil, errXcSyntax
		}
		c := p.b[p.pos]
		if c == '>' {
			p.pos++
			break
		}
		if !xcIsSpace(c) {
			digits = append(digits, c)
		}
	}
	if len(digits)%2 == 1 {
		digits = append(digits, '0')
	}
	out := make([]byte, len(digits)/2)
	for i := range out {
		v, err := strconv.ParseUint(string(digits[2*i:2*i+2]), 16, 8)
		if err != nil {
			return nil, errXcSyntax
		}
		out[i] = byte(v)
	}
	return xcStr(out), nil
}

func (p *xcParser) number() (interface{}, error) {
	s := p.pos
	for p.pos < len(p.b) && strings.IndexByte("0123456789+-.", p.b[p.pos]) >= 0 {
		p.pos++
	}
	tok := string(p.b[s:p.pos])
	if p.pos < len(p.b) && !xcIsSpace(p.b[p.pos]) && !xcIsDelim(p.b[p.pos]) {
		return nil, errXcSyntax
	}
	if strings.Contains(tok, ".") {
		f, err := strconv.ParseFloat(tok, 64)
		if err != nil {
			return nil, errXcSyntax
		}
		return f, nil
	}
	n, err := strconv.ParseInt(tok, 10, 64)
	if err != nil {
		return nil, errXcSyntax
	}
	if n >= 0 && tok[0] != '+' {
		save := p.pos
		p.skip()
		if g, ok := p.uint(); ok {
			p.skip()
			if p.keyword("R") {
				if n >= xcMaxObjectNumb || g > 65535 {
					return nil, errXcSyntax
				}
				return xcRef{int(n), int(g)}, nil
			}
		}
		p.pos = save
	}
	return n, nil
}

// indirect — «n g obj … endobj» with a direct stream /Length only (the validator's indirect(nil)).
func (p *xcParser) indirect() (interface{}, error) {
	p.skipSpace()
	n, ok1 := p.uint()
	p.skipSpace()
	g, ok2 := p.uint()
	p.skipSpace()
	if !ok1 || !ok2 || n >= xcMaxObjectNumb || g > 65535 || !p.keyword("obj") {
		return nil, errXcSyntax
	}
	val, err := p.value(0)
	if err != nil {
		return nil, err
	}
	p.skip()
	if d, ok := val.(xcDict); ok && p.keyword("stream") {
		if p.pos < len(p.b) && p.b[p.pos] == '\r' {
			p.pos++
		}
		if p.pos >= len(p.b) || p.b[p.pos] != '\n' {
			return nil, errXcSyntax
		}
		p.pos++
		size, ok := d["Length"].(int64)
		if !ok || size < 0 || size > int64(len(p.b)-p.pos) {
			return nil, errXcSyntax
		}
		val = xcStream{dict: d, data: p.b[p.pos : p.pos+int(size)]}
		p.pos += int(size)
		p.skipSpace()
		if !p.keyword("endstream") {
			return nil, errXcSyntax
		}
		p.skip()
	}
	if !p.keyword("endobj") {
		return nil, errXcSyntax
	}
	return val, nil
}

func (p *xcParser) startxref() (int, bool) {
	p.skipGap()
	if !p.keyword("startxref") {
		return 0, false
	}
	p.skipGap()
	n, ok := p.uint()
	p.skipGap()
	if !ok || n > int64(len(p.b)) || !bytes.HasPrefix(p.b[p.pos:], []byte("%%EOF")) {
		return 0, false
	}
	p.pos += len("%%EOF")
	return int(n), true
}

func (b *xcBudget) decode(s xcStream) ([]byte, error) {
	single := func(v interface{}) (interface{}, error) {
		a, ok := v.(xcArr)
		switch {
		case !ok:
			return v, nil
		case len(a) == 0:
			return nil, nil
		case len(a) == 1:
			return a[0], nil
		}
		return nil, errXcSyntax
	}
	filter, err := single(s.dict["Filter"])
	if err != nil {
		return nil, err
	}
	if filter == nil {
		return s.data, nil
	}
	if filter != xcName("FlateDecode") {
		return nil, errXcSyntax
	}
	zr, err := zlib.NewReader(bytes.NewReader(s.data))
	if err != nil {
		return nil, errXcSyntax
	}
	out, err := ioutil.ReadAll(io.LimitReader(zr, int64(b.inflate)+1))
	if err != nil {
		return nil, errXcSyntax
	}
	if b.inflate -= len(out); b.inflate < 0 {
		return nil, errXcLimit
	}
	parms, err := single(s.dict["DecodeParms"])
	if err != nil {
		return nil, err
	}
	if parms == nil {
		return out, nil
	}
	pd, ok := parms.(xcDict)
	if !ok {
		return nil, errXcSyntax
	}
	intOr := func(key string, def int64) int64 {
		switch v := pd[key].(type) {
		case nil:
			return def
		case int64:
			return v
		}
		return -1
	}
	pred, cols := intOr("Predictor", 1), intOr("Columns", 1)
	if pred == 1 {
		return out, nil
	}
	if pred < 10 || pred > 15 || cols < 1 || cols > 1<<16 || intOr("Colors", 1) != 1 || intOr("BitsPerComponent", 8) != 8 {
		return nil, errXcSyntax
	}
	return xcUnPNG(out, int(cols))
}

func xcUnPNG(in []byte, cols int) ([]byte, error) {
	if len(in)%(cols+1) != 0 {
		return nil, errXcSyntax
	}
	out := make([]byte, 0, len(in)/(cols+1)*cols)
	prev := make([]byte, cols)
	for ; len(in) > 0; in = in[cols+1:] {
		row := in[1 : cols+1]
		cur := make([]byte, cols)
		for i, x := range row {
			var left, upLeft byte
			if i > 0 {
				left, upLeft = cur[i-1], prev[i-1]
			}
			up := prev[i]
			switch in[0] {
			case 0:
			case 1:
				x += left
			case 2:
				x += up
			case 3:
				x += left&up + (left^up)>>1
			case 4:
				pa, pb, pc := xcAbs(int(up)-int(upLeft)), xcAbs(int(left)-int(upLeft)), xcAbs(int(left)+int(up)-2*int(upLeft))
				switch {
				case pa <= pb && pa <= pc:
					x += left
				case pb <= pc:
					x += up
				default:
					x += upLeft
				}
			default:
				return nil, errXcSyntax
			}
			cur[i] = x
		}
		out = append(out, cur...)
		prev = cur
	}
	return out, nil
}

func xcAbs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func xcEqual(a, b interface{}) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool, xcRef, xcName, xcStr, int64, float64:
		return a == b
	case xcArr:
		y, ok := b.(xcArr)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !xcEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	case xcDict:
		y, ok := b.(xcDict)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			if w, has := y[k]; !has || !xcEqual(v, w) {
				return false
			}
		}
		return true
	case xcStream:
		y, ok := b.(xcStream)
		return ok && bytes.Equal(x.data, y.data) && xcEqual(x.dict, y.dict)
	}
	return false
}

func xcOnlyKeys(d xcDict, keys ...string) bool {
	for k := range d {
		found := false
		for _, key := range keys {
			if k == key {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

const (
	xcFree = iota + 1
	xcUse
	xcComp
)

// xcEnt — xcUse: off = byte offset; xcComp: off = object stream number, idx = index in it.
type xcEnt struct {
	kind          uint8
	off, gen, idx int
}

func (e xcEnt) inUse() bool { return e.kind == xcUse || e.kind == xcComp }

// xcUseEnt — an 'n' / type 1 entry; offset 0 (the file header) is free.
func xcUseEnt(off, gen int) xcEnt {
	if off == 0 {
		return xcEnt{kind: xcFree}
	}
	return xcEnt{kind: xcUse, off: off, gen: gen}
}

type xcSection struct {
	off, start int
	trailer    xcDict
	ents       map[int]xcEnt
	stmStart   int
	stmFree    map[int]bool
}

type xcView struct {
	b        []byte
	budget   *xcBudget
	sections []xcSection
	xref     map[int]xcEnt
}

func (v *xcView) parser(pos int) *xcParser {
	return &xcParser{b: v.b, pos: pos, budget: v.budget}
}

// xcOpen — the validator's openView without object parsing.
func xcOpen(b []byte) (*xcView, error) {
	v := &xcView{b: b, budget: &xcBudget{nodes: xcMaxNodes, inflate: xcMaxInflate}, xref: map[int]xcEnt{}}
	tail := len(b) - 1024
	if tail < 0 {
		tail = 0
	}
	i := bytes.LastIndex(b[tail:], []byte("startxref"))
	if i < 0 {
		return nil, errXcSyntax
	}
	p := v.parser(tail + i)
	off, ok := p.startxref()
	if !ok || !xcAllGap(b[p.pos:]) {
		return nil, errXcSyntax
	}
	seen := map[int]bool{}
	starts := map[int]bool{}
	for {
		if len(v.sections) == xcMaxSections || seen[off] || off >= len(b) {
			return nil, errXcSyntax
		}
		seen[off] = true
		sec, err := v.section(off)
		if err != nil {
			return nil, err
		}
		v.sections = append(v.sections, sec)
		if sec.trailer["Encrypt"] != nil {
			return nil, errXcSyntax
		}
		for _, at := range []int{sec.start, sec.stmStart} {
			if at == 0 {
				continue
			}
			if starts[at] {
				return nil, errXcSyntax
			}
			starts[at] = true
		}
		prev, has := sec.trailer["Prev"]
		if !has {
			break
		}
		n, ok := prev.(int64)
		if !ok || n < 0 || n >= int64(len(b)) {
			return nil, errXcSyntax
		}
		off = int(n)
	}
	from := map[int]int{}
	for i, sec := range v.sections {
		for num, e := range sec.ents {
			if _, newer := v.xref[num]; !newer {
				v.xref[num], from[num] = e, i
			}
		}
	}
	older := map[int]bool{}
	for i := len(v.sections) - 1; i >= 0; i-- {
		sec := v.sections[i]
		for num := range sec.stmFree {
			if from[num] == i && older[num] {
				return nil, errXcSyntax
			}
		}
		for num, e := range sec.ents {
			if e.inUse() {
				older[num] = true
			}
		}
	}
	size, ok := v.sections[0].trailer["Size"].(int64)
	if !ok {
		return nil, errXcSyntax
	}
	for num, e := range v.xref {
		if e.inUse() && (int64(num) >= size || num == 0) || e.kind == xcComp && int64(e.off) >= size {
			return nil, errXcSyntax
		}
	}
	return v, nil
}

func (v *xcView) section(off int) (xcSection, error) {
	p := v.parser(off)
	p.skipGap()
	sec := xcSection{off: off, start: p.pos, ents: map[int]xcEnt{}}
	if p.pos >= len(p.b) || p.b[p.pos] != 'x' && (p.b[p.pos] < '0' || p.b[p.pos] > '9') {
		return sec, errXcSyntax
	}
	set := func(num int64, e xcEnt) error {
		if num >= xcMaxObjectNumb {
			return errXcSyntax
		}
		if _, dup := sec.ents[int(num)]; dup {
			return errXcSyntax
		}
		sec.ents[int(num)] = e
		return v.budget.node()
	}
	if p.keyword("xref") {
		for {
			p.skipSpace()
			if p.keyword("trailer") {
				break
			}
			first, ok1 := p.uint()
			p.skipSpace()
			count, ok2 := p.uint()
			if !ok1 || !ok2 || first >= xcMaxObjectNumb || count > xcMaxObjectNumb {
				return sec, errXcSyntax
			}
			p.skipGap()
			for i := int64(0); i < count; i++ {
				if p.pos+20 > len(p.b) {
					return sec, errXcSyntax
				}
				row := p.b[p.pos : p.pos+20]
				o, err1 := strconv.ParseUint(string(row[:10]), 10, 63)
				g, err2 := strconv.ParseUint(string(row[11:16]), 10, 32)
				eol := string(row[18:])
				if err1 != nil || err2 != nil || row[10] != ' ' || row[16] != ' ' || eol != " \n" && eol != " \r" && eol != "\r\n" ||
					o > uint64(len(p.b)) || g > 65535 {
					return sec, errXcSyntax
				}
				if first+i == 0 && row[17] != 'f' || first == 1 && i == 0 && row[17] == 'f' {
					return sec, errXcSyntax
				}
				var e xcEnt
				switch row[17] {
				case 'n':
					e = xcUseEnt(int(o), int(g))
				case 'f':
					e = xcEnt{kind: xcFree}
				default:
					return sec, errXcSyntax
				}
				p.pos += 20
				if err := set(first+i, e); err != nil {
					return sec, err
				}
			}
		}
		t, err := p.value(0)
		if err != nil {
			return sec, err
		}
		d, ok := t.(xcDict)
		if !ok {
			return sec, errXcSyntax
		}
		sec.trailer = d
		return sec, v.hybrid(&sec)
	}
	d, err := v.xrefStream(p, set)
	if err != nil {
		return sec, err
	}
	sec.trailer = d
	return sec, nil
}

// xcHybridKeys — the keys of a /XRefStm stream dictionary; /Prev /Root /Info /ID equal to the trailer's.
var xcHybridKeys = []string{"Type", "Size", "W", "Index", "Length", "Filter", "DecodeParms", "Prev", "Root", "Info", "ID"}

func (v *xcView) hybrid(sec *xcSection) error {
	x, has := sec.trailer["XRefStm"]
	if !has {
		return nil
	}
	off, ok := x.(int64)
	if !ok || off <= 0 || off >= int64(len(v.b)) || int(off) == sec.off {
		return errXcSyntax
	}
	p := v.parser(int(off))
	p.skipGap()
	start := p.pos
	if start >= len(v.b) || v.b[start] < '0' || v.b[start] > '9' || start == sec.start {
		return errXcSyntax
	}
	stm := map[int]xcEnt{}
	set := func(num int64, e xcEnt) error {
		if num >= xcMaxObjectNumb {
			return errXcSyntax
		}
		if _, dup := stm[int(num)]; dup {
			return errXcSyntax
		}
		stm[int(num)] = e
		return v.budget.node()
	}
	sd, err := v.xrefStream(p, set)
	if err != nil {
		return err
	}
	if !xcOnlyKeys(sd, xcHybridKeys...) {
		return errXcSyntax
	}
	for _, k := range []string{"Prev", "Root", "Info", "ID"} {
		if sd[k] != nil && !xcEqual(sd[k], sec.trailer[k]) {
			return errXcSyntax
		}
	}
	ss, _ := sd["Size"].(int64)
	if ts, ok := sec.trailer["Size"].(int64); !ok || ss > ts {
		return errXcSyntax
	}
	sec.stmStart, sec.stmFree = start, map[int]bool{}
	for num, e := range stm {
		t, inTable := sec.ents[num]
		switch {
		case t.inUse():
			if e.inUse() && e != t {
				return errXcSyntax
			}
		case inTable && e.inUse():
			return errXcSyntax
		case e.inUse():
			sec.ents[num] = e
		case !inTable:
			sec.ents[num] = e
			sec.stmFree[num] = true
		}
	}
	return nil
}

func (v *xcView) xrefStream(p *xcParser, set func(int64, xcEnt) error) (xcDict, error) {
	o, err := p.indirect()
	if err != nil {
		return nil, err
	}
	st, ok := o.(xcStream)
	if !ok || st.dict["Type"] != xcName("XRef") {
		return nil, errXcSyntax
	}
	data, err := v.budget.decode(st)
	if err != nil {
		return nil, err
	}
	w, ok := st.dict["W"].(xcArr)
	if !ok || len(w) != 3 {
		return nil, errXcSyntax
	}
	var width [3]int
	for i, x := range w {
		n, ok := x.(int64)
		if !ok || n < 0 || n > 7 {
			return nil, errXcSyntax
		}
		width[i] = int(n)
	}
	size, ok := st.dict["Size"].(int64)
	if !ok || size < 0 {
		return nil, errXcSyntax
	}
	index := xcArr{int64(0), size}
	if ix, has := st.dict["Index"]; has {
		if index, ok = ix.(xcArr); !ok || len(index)%2 != 0 {
			return nil, errXcSyntax
		}
	}
	row := width[0] + width[1] + width[2]
	if row == 0 {
		return nil, errXcSyntax
	}
	field := func(n int) int {
		x := 0
		for _, c := range data[:n] {
			x = x<<8 | int(c)
		}
		data = data[n:]
		return x
	}
	for i := 0; i < len(index); i += 2 {
		first, ok1 := index[i].(int64)
		count, ok2 := index[i+1].(int64)
		if !ok1 || !ok2 || first < 0 || first >= xcMaxObjectNumb || count < 0 || count > int64(len(data)/row) {
			return nil, errXcSyntax
		}
		for j := int64(0); j < count; j++ {
			kind := 1
			if width[0] > 0 {
				kind = field(width[0])
			}
			f2, f3 := field(width[1]), field(width[2])
			if first+j == 0 && kind != 0 {
				return nil, errXcSyntax
			}
			var e xcEnt
			switch kind {
			case 0:
				e = xcEnt{kind: xcFree}
			case 1:
				if f3 > 65535 {
					return nil, errXcSyntax
				}
				e = xcUseEnt(f2, f3)
			case 2:
				if f2 >= xcMaxObjectNumb || f3 >= xcMaxObjectNumb {
					return nil, errXcSyntax
				}
				e = xcEnt{kind: xcComp, off: f2, idx: f3}
			default:
				return nil, errXcSyntax
			}
			if err := set(first+j, e); err != nil {
				return nil, err
			}
		}
	}
	if len(data) != 0 {
		return nil, errXcSyntax
	}
	return st.dict, nil
}

// checkXref applies the e-ID rules to r's file; for a hybrid file it replaces r's object table
// with the validator's.
func (r *Reader) checkXref() error {
	b := make([]byte, r.end)
	if n, _ := r.f.ReadAt(b, 0); int64(n) != r.end {
		return fmt.Errorf("malformed PDF: cannot read the file for the xref check")
	}
	if r.budget != nil {
		if berr := r.budget.charge(chargeRead, r.end); berr != nil {
			return berr
		}
	}
	v, err := xcOpen(b)
	if err != nil {
		return fmt.Errorf("malformed PDF: %v", err)
	}
	if !r.hybrid {
		return nil
	}
	// Every in-use number is below /Size (xcOpen); the table ends after the last of them.
	n := 0
	for num, e := range v.xref {
		if e.inUse() && num+1 > n {
			n = num + 1
		}
	}
	if r.budget != nil {
		if berr := r.budget.charge(chargeDecoded, int64(n)*xrefEntryBytes); berr != nil {
			return berr
		}
	}
	table := make([]xref, n)
	for num, e := range v.xref {
		switch e.kind {
		case xcUse:
			table[num] = xref{ptr: objptr{uint32(num), uint16(e.gen)}, offset: int64(e.off)}
		case xcComp:
			table[num] = xref{ptr: objptr{uint32(num), 0}, inStream: true, stream: objptr{uint32(e.off), 0}, offset: int64(e.idx)}
		}
	}
	r.xref = table
	r.XrefInformation.ItemCount = int64(len(table))
	return nil
}
