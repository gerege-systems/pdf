// Work and memory limits for a Reader (v0.1.5).

package pdf

import (
	"errors"
	"fmt"
	"io"
	"sync"
)

// Options configures NewReaderOptions. A nil *Options, or the zero value, gives exactly the
// Reader NewReader returns.
type Options struct {
	// Password, if not nil, is called repeatedly to obtain passwords for an encrypted file,
	// as the pw argument of NewReaderEncrypted.
	Password func() string

	// Budget, if not nil, bounds the work done by the Reader. Several Readers may share one
	// Budget (for example every Reader of one request); it is safe for concurrent use.
	Budget *Budget

	// MaxObjStmCache bounds the decoded object-stream bytes the Reader keeps so that each
	// object stream is decoded once. 0 means DefaultMaxObjStmCache; a negative value disables
	// the cache (every lookup decodes its object stream again, as v0.1.4 did).
	MaxObjStmCache int64

	// StrictXref applies the e-ID validator's cross-reference rules (xrefcheck.go) to every file:
	// a document whose xref the validator rejects does not open. Files whose classic trailer has
	// /XRefStm (hybrid-reference) are always read under these rules.
	StrictXref bool
}

// DefaultMaxObjStmCache is the decoded object-stream bytes a Reader keeps by default.
// An object stream that does not fit in what is left is not kept: its lookups decode it again.
const DefaultMaxObjStmCache = 8 << 20

// Bounds on stream decode parameters. The FlateDecode PNG predictor allocates two rows of
// 1+/Columns bytes; a /Columns of 10^9 was an unrecoverable out-of-memory. Real images and
// cross-reference streams are far below these.
const (
	maxPredictorColumns  = 1 << 20 // /Columns
	maxPredictorColors   = 32      // /Colors
	maxPredictorRowBytes = 1 << 23 // ceil(/Colors × /BitsPerComponent × /Columns / 8)
)

// Bounds applied while reading the cross-reference data.
const (
	maxXrefEntries = 1 << 23 // object numbers (PDF 32000-1 Annex C: 8 388 607 indirect objects)
	maxXrefWidth   = 32      // bytes in one /W field of a cross-reference stream
	xrefEntryBytes = 32      // memory of one table entry, charged to Budget.MaxDecoded
)

// maxResolveDepth bounds how many indirect references one lookup may follow inside itself
// (an object in an object stream → its container → the container's /Length …). Well-formed
// files need two or three levels.
const maxResolveDepth = 64

// A Budget bounds the work of the Readers that share it. A zero limit means no limit.
//
// Read counts the bytes the parser consumes (from the file, and from decoded object streams
// kept in memory), the raw stream bytes read from the file and the %%EOF search; Decoded counts
// the bytes each stream filter (FlateDecode, the PNG predictor, and the inflated input the
// predictor consumes) produces, and 32 bytes per cross-reference table entry. Once a limit is passed the Budget
// stays exceeded: every later indirect lookup of a Reader using it panics with the
// *BudgetError, and every stream read returns it as an error, so a caller that recovers a
// parse error and carries on cannot keep doing work. Err reports it.
type Budget struct {
	MaxRead    int64
	MaxDecoded int64

	mu      sync.Mutex
	read    int64
	decoded int64
	err     *BudgetError
}

// ErrBudgetExceeded is matched (errors.Is) by every *BudgetError.
var ErrBudgetExceeded = errors.New("pdf: work budget exceeded")

// BudgetError reports which limit of a Budget was passed.
type BudgetError struct {
	Resource string // "read" or "decoded"
	Limit    int64
}

func (e *BudgetError) Error() string {
	return fmt.Sprintf("pdf: %s budget of %d bytes exceeded", e.Resource, e.Limit)
}

// Is makes errors.Is(err, ErrBudgetExceeded) true.
func (e *BudgetError) Is(target error) bool { return target == ErrBudgetExceeded }

// Read returns the bytes charged as read so far.
func (b *Budget) Read() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.read
}

// Decoded returns the bytes charged as decoded so far.
func (b *Budget) Decoded() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.decoded
}

// Err returns the *BudgetError once a limit has been passed, nil before.
func (b *Budget) Err() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err == nil {
		return nil
	}
	return b.err
}

type budgetKind int

const (
	chargeRead budgetKind = iota
	chargeDecoded
)

// charge adds n bytes of kind k. It returns the *BudgetError when the limit is (or already
// was) passed. A negative n refunds bytes charged ahead of use; it never clears the error.
func (b *Budget) charge(k budgetKind, n int64) *BudgetError {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	switch k {
	case chargeRead:
		b.read += n
		if b.MaxRead > 0 && b.read > b.MaxRead {
			b.err = &BudgetError{"read", b.MaxRead}
		}
	case chargeDecoded:
		b.decoded += n
		if b.MaxDecoded > 0 && b.decoded > b.MaxDecoded {
			b.err = &BudgetError{"decoded", b.MaxDecoded}
		}
	}
	return b.err
}

// check panics with the budget's error once it is exceeded (nil budget: never).
func (b *Budget) check() {
	if b == nil {
		return
	}
	if err := b.charge(chargeRead, 0); err != nil {
		panic(err)
	}
}

// budgetReader charges what r returns to a budget; past the limit it returns the *BudgetError.
type budgetReader struct {
	r io.Reader
	b *Budget
	k budgetKind
}

func (c *budgetReader) Read(p []byte) (int, error) {
	if err := c.b.charge(c.k, 0); err != nil {
		return 0, err
	}
	n, err := c.r.Read(p)
	if berr := c.b.charge(c.k, int64(n)); berr != nil {
		return n, berr
	}
	return n, err
}

// resolveGuard follows one lookup through the references it resolves internally (object
// stream containers, their /Extends, the /Length, /Filter and /DecodeParms their decoding
// reads). A reference met again inside its own resolution is a cycle: v0.1.4 recursed until
// the goroutine stack overflowed, a fatal error recover cannot catch. The guard lives on the
// call stack, so concurrent lookups on one Reader do not share it.
type resolveGuard struct {
	stack []objptr
}

func (g *resolveGuard) push(ptr objptr) {
	for _, p := range g.stack {
		if p == ptr {
			panic(fmt.Errorf("malformed PDF: reference cycle resolving %d %d R", ptr.id, ptr.gen))
		}
	}
	if len(g.stack) >= maxResolveDepth {
		panic(fmt.Errorf("malformed PDF: references nested deeper than %d levels", maxResolveDepth))
	}
	g.stack = append(g.stack, ptr)
}

func (g *resolveGuard) pop() { g.stack = g.stack[:len(g.stack)-1] }

// objStmKey identifies one object stream: its reference and where its data starts (a stream
// written directly inside another dictionary carries its parent's reference).
type objStmKey struct {
	ptr    objptr
	offset int64
	n      int
	first  int64
}

// objStm is one decoded object stream and the index of its header.
type objStm struct {
	data []byte
	// chunks are the sizes the decoder returned, read with the requests a buffer makes, so
	// that the header scan sees the buffer states the v0.1.4 lookup loop saw.
	chunks []int
	// What reading past data yields: tailErr (io.EOF for a clean end), or tailPanic when
	// the decoder panicked there.
	tailErr   error
	tailPanic interface{}
	// offs maps an object number to its first pair in the header, as the v0.1.4 scan read
	// it (a token that is not an integer counts as 0).
	offs map[uint32]objStmPair
	// scanPanic is what the header scan panicked with after the pairs in offs, if anything:
	// a lookup of an object number not in offs fails with it, as the v0.1.4 scan did.
	scanPanic interface{}
	size      int64 // bytes charged to the cache
}

// objStmPair is one header entry: the member's offset relative to /First, and where the
// buffer's loaded data started once the pair was read. v0.1.4 seeked to /First+offset in that
// buffer and could not go back before its loaded data (a negative index: a runtime panic).
type objStmPair struct {
	off        int64
	chunkStart int64
}

// objStmCache holds a Reader's decoded object streams.
type objStmCache struct {
	max     int64
	mu      sync.Mutex
	used    int64
	streams map[objStmKey]*objStm
	tooBig  map[objStmKey]bool
}

func newObjStmCache(max int64) *objStmCache {
	if max == 0 {
		max = DefaultMaxObjStmCache
	}
	if max < 0 {
		return nil
	}
	return &objStmCache{max: max, streams: map[objStmKey]*objStm{}, tooBig: map[objStmKey]bool{}}
}

func (c *objStmCache) get(k objStmKey) (s *objStm, tooBig bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.streams[k], c.tooBig[k]
}

// room is how many decoded bytes a new entry may still take.
func (c *objStmCache) room() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.max - c.used
}

func (c *objStmCache) put(k objStmKey, s *objStm) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.streams[k] != nil {
		return // decoded concurrently: keep the first
	}
	if c.used+s.size > c.max {
		c.tooBig[k] = true
		return
	}
	c.used += s.size
	c.streams[k] = s
}

func (c *objStmCache) markTooBig(k objStmKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tooBig[k] = true
}

// errTooBig stops decoding an object stream that does not fit in the cache.
var errTooBig = errors.New("object stream larger than the cache")

// bufferSize is the capacity of a buffer's data (newBuffer).
const bufferSize = 4096

// decodeObjStm reads all of rd (at most limit bytes) with the requests a buffer reading it
// would make, and stops where a buffer stops: at the first read that returns no data and an
// error (buffer.reload ignores an error that comes with data). It records that ending — the
// error, or the decoder's panic — so that a replay gives a buffer the same bytes, in the same
// pieces, with the same ending a lazy read met. errTooBig: more than limit bytes.
func decodeObjStm(rd io.Reader, limit int64) (s *objStm, err error) {
	s = &objStm{}
	var buf []byte
	done := false
	defer func() {
		if done {
			return
		}
		p := recover()
		if be, ok := p.(*BudgetError); ok {
			panic(be)
		}
		s.data, s.tailErr, s.tailPanic = buf, nil, p
		if p == nil { // panic(nil) under Go 1.17 semantics
			s.tailPanic = "panic(nil) decoding object stream"
		}
		err = nil
	}()
	for {
		req := bufferSize - len(buf)%bufferSize
		if cap(buf)-len(buf) < req {
			c := 2*cap(buf) + req // grow geometrically, but never far past limit
			if lim := limit + int64(bufferSize+req); int64(c) > lim {
				c = int(lim)
			}
			if c < len(buf)+req {
				c = len(buf) + req
			}
			nb := make([]byte, len(buf), c)
			copy(nb, buf)
			buf = nb
		}
		n, rerr := rd.Read(buf[len(buf) : len(buf)+req])
		if n > 0 {
			buf = buf[:len(buf)+n]
			s.chunks = append(s.chunks, n)
			if int64(len(buf)) > limit {
				done = true
				return nil, errTooBig
			}
			continue
		}
		if rerr != nil {
			done = true
			var be *BudgetError
			if errors.As(rerr, &be) {
				panic(be)
			}
			// Keep exactly what was decoded: no spare capacity in the cache.
			s.data = append([]byte(nil), buf...)
			s.chunks = append([]int(nil), s.chunks...)
			s.tailErr = rerr
			return s, nil
		}
	}
}

// replayReader yields data[pos:] — in the recorded pieces when chunked — and then the
// recorded ending of an object stream.
type replayReader struct {
	s       *objStm
	pos     int
	chunked bool
	chunk   int
}

func (r *replayReader) Read(p []byte) (int, error) {
	if r.pos < len(r.s.data) {
		end := len(r.s.data)
		if r.chunked && r.chunk < len(r.s.chunks) {
			end = r.pos + r.s.chunks[r.chunk]
			r.chunk++
		}
		n := copy(p, r.s.data[r.pos:end])
		r.pos += n
		return n, nil
	}
	if r.s.tailPanic != nil {
		panic(r.s.tailPanic)
	}
	return 0, r.s.tailErr
}

// scanObjStmHeader indexes the first n "objnum offset" pairs of s exactly as the v0.1.4
// lookup loop read them: a token that is not an integer counts as 0, the first pair of an
// object number wins, and the scan stops at the end of the data.
func scanObjStmHeader(s *objStm, n int) {
	s.offs = map[uint32]objStmPair{}
	defer func() {
		if p := recover(); p != nil {
			if be, ok := p.(*BudgetError); ok {
				panic(be)
			}
			s.scanPanic = p
		}
	}()
	b := newBuffer(&replayReader{s: s, chunked: true}, 0)
	b.allowEOF = true
	for i := 0; i < n && !b.eof; i++ {
		id, _ := b.readToken().(int64)
		off, _ := b.readToken().(int64)
		if _, ok := s.offs[uint32(id)]; !ok {
			s.offs[uint32(id)] = objStmPair{off: off, chunkStart: b.offset - int64(len(b.buf))}
		}
	}
}
