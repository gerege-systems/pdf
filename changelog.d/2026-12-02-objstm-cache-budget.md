### Security — object-stream cache, reference-cycle guard, decode bounds, work budget

- **What:**
  - **Object streams are decoded once per Reader.** The decoded bytes and the header's member index are kept
    (`Options.MaxObjStmCache`, default 8 MiB per Reader; a stream that does not fit is decoded per lookup as
    before). A member is parsed from the kept bytes; the replay reproduces v0.1.4's lookup exactly — the same
    bytes in the same pieces, the same ending (decode error or panic), first pair of a number wins, a header
    scan that failed before the number fails it, and an offset before the buffer's loaded data still fails.
    `budget.go`, `read.go` (`objStmMember`, `cachedObjStm`, `objStmParse`).
  - **Reference cycles inside one lookup panic** ("reference cycle resolving N G R") instead of recursing until a
    fatal stack overflow: an object-stream container whose `/Length`, `/Filter`, `/DecodeParms` (or `/Type`,
    `/N`, `/First`, `/Extends`) refers into itself, a container listed inside itself, two containers referring
    into each other. The guard follows the lookup on the call stack (64 levels at most), so it needs no shared
    state.
  - **Bounds:** FlateDecode `/Predictor 12` with `/Columns` outside 0…2^20, `/Colors` outside 1…32, a
    `/BitsPerComponent` other than 1, 2, 4, 8, 16, or a row over 8 MiB panics before allocating (v0.1.4:
    `/Columns 10^9` was an unrecoverable out-of-memory). Cross-reference streams with `/Size`, `/Index` or
    object numbers ≥ 2^23, `/W` fields over 32 bytes, negative or all zero, `/Index` totals over 2^23, and xref tables with
    object numbers ≥ 2^23 are errors instead of multi-gigabyte allocations or unbounded loops.
  - **Work budget:** `NewReaderOptions(f, size, &Options{Budget: b})`. A `Budget` (shareable between Readers,
    safe for concurrent use) bounds `MaxRead` — bytes the parser consumes from the file and from kept object
    streams, raw stream bytes, the `%%EOF` search — and `MaxDecoded` — bytes each stream filter outputs, the inflated input of the PNG predictor (which
    may output nothing for it), 32 bytes per cross-reference entry.
    Exceeded: `NewReaderOptions` returns the `*BudgetError` (`errors.Is(err, ErrBudgetExceeded)`); lookups
    panic with it (the library's error channel, as for every parse error); stream reads return it; the Budget
    stays exceeded (`Budget.Err`), so a caller that recovers and continues cannot keep working.
  - `NewReader`, `NewReaderEncrypted`, every exported name and every unexported field the e-ID SDK reads by
    reflection (`xref.ptr/inStream/stream/offset`, `objptr.id/gen`, `stream.hdr/offset`) are unchanged.
    `NewReader` has no budget.
- **Why:** the 2026-12-01 review of the e-ID validator traced most bypasses to the library: every member lookup
  re-inflated its object stream and re-scanned the header (a pass over all members is quadratic), `/Columns` sized
  an unbounded buffer, cyclic stream parameters overflowed the stack, and nothing bounded the work of one
  document. The SDK and the CA metered the library from outside (`pdfwork`).
- **Review:** independent review (opus) found four issues, all fixed before merge: the cached decode stopped at
  a read that returned data with an error (`buffer.reload` reads on; the predictor returns that); the default cache
  (now 8 MiB, growth capped at the limit, kept copies trimmed); predictor input not charged (`/Columns 0`); `/W
  [0 0 0]` and uncharged xref-table memory.
- **Verified (CI):** `go test -race ./...` on Go 1.18 and stable — `budget_test.go`: cached ≡ uncached (v0.1.4
  code path) on 16 malformed object-stream shapes and `FuzzObjStmCacheMatchesUncached` (60 s in CI), one decode
  per stream (uncached ≥ 50×), cycles, predictor/xref bounds with positive controls, budget (read, decoded,
  stream read, open, shared, no-limit identity), concurrent lookups; `go vet`; linux/amd64 build. Equivalence job:
  the e-ID Go SDK suite (pinned SHA) against v0.1.4 and this version, its `EID_VALIDATE_CORPUS` Extract corpus
  `diff -r` identical, and `scripts/equiv` object-graph/stream/page-text dumps identical for every PDF of the SDK
  repository and corpus.
