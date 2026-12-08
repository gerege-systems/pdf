# Changelog

## v0.1.6 — 2026-12-08

### xref: hybrid-reference PDF (`/XRefStm`) ба e-ID validator-ийн xref дүрэм (`Options.StrictXref`)

- **Өмнө:** classic xref хүснэгтийн trailer-ийн `/XRefStm`-ийг огт уншдаггүй байсан — зөвхөн тэр stream-д бүртгэгдсэн
  (ObjStm доторх) объектууд үл харагдана; e-ID Go SDK-ийн signer Word зэрэг hybrid файлыг хүснэгтийн хагас харагдацаар
  уншиж, validator-ийн татгалзах xref-тэй файлд ч гарын үсэг зурах боломжтой байв.
- **Одоо:** `xrefcheck.go` — e-ID validator-ийн xref дүрмийн (ca-eidmongolia-mn `365324d1`,
  `server/internal/validate/pdfobj.go`: `openView`, `section`, `hybrid`, `xrefStream` ба тэдгээрийн parser) мөр-мөрийн
  port; `docs/specs/hybrid-xref.md` R1–R4, R7, R8. Гинжинд `/XRefStm` бүхий (hybrid) файл үргэлж энэ дүрмээр уншигдаж,
  объектын хүснэгт нь validator-ийнхтэй ижил болно (Word-ийн хэлбэр нээгдэнэ, объект 5 нь ObjStm-ээс). Шинэ
  `Options.StrictXref` бүх файлд ижил дүрэм хэрэглэнэ (validator татгалзах xref → `NewReaderOptions` алдаа). `/XRefStm`-гүй
  файл `StrictXref`-гүй үед өмнөхтэй яг ижил уншигдана. `%%EOF` хайлтын цонх бүхэлдээ зай байхад `NewReader` slice-ийн
  хязгаараар panic хийдэг байсныг зассан (цонхыг өргөсгөж үргэлжилнэ).
- **Яагаад:** SDK signer validator-ийн татгалзах файлд гарын үсэг зурахгүй, хүлээн авах hybrid файлыг бүтэн харах; дүрэм
  нэг газар (validator-оос хуулсан), дахин синк хийхэд хялбар.
- **Хаана:** `xrefcheck.go`, `read.go` (`newReader`, `readXrefTable` — `hybrid` тэмдэг), `budget.go` (`Options.StrictXref`),
  `hybrid_test.go`, `testdata/hybrid-xref/` (validator-ийн 01–30 fixture, README, gen.py байт-ижлээр),
  `.github/workflows/ci.yml` (gofmt жагсаалт).
- **Шалгасан:** PR-ийн CI (`test` 1.18/stable, `fuzz`, `equivalence`, `changelog`); локалд зөвхөн `gofmt -l`.

## v0.1.5 — 2026-12-02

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

## v0.1.4 — 2026-11-04

### Security — bound object nesting depth (fatal stack overflow)

- **What:** `readObject` now panics with "objects nested deeper than 1000 levels" (a normal parse error that
  callers already `recover`) once arrays, dictionaries or nested `N G obj` definitions exceed `maxObjectDepth`
  = 1000 levels. `lex.go`, tests in `depth_test.go`.
- **Why:** the recursion was unbounded. A few megabytes of `[[[[…` or `1 0 obj 1 0 obj …` — compressed to a few
  kilobytes inside a FlateDecode object stream — overflowed the goroutine stack (1 GB by default): `fatal error:
  stack overflow`, which kills the whole process and cannot be recovered. The e-ID CA and Go SDK pre-scan for
  deep nesting, but that scan missed objects reached through a non-integer object stream offset (read as 0 here)
  and nested `N G obj` chains.
- **Verified:** `go test ./...` (new tests fail with `fatal error: stack overflow` under a 32 MiB stack without
  the limit), `go vet`, `GOOS=linux GOARCH=amd64 go build ./...`; e-ID CA corpus replay (683 PDFs × 2
  profiles) byte-identical.

## v0.1.3 — 2026-11-04

### Changed — module path `github.com/gerege-systems/pdf`

- **What:** the digitorus/pdf v0.1.2 fork with the 2026-10-21 DoS hardening (`6255353`, `f931f72`, formerly
  `github.com/craftzbay/pdf v0.1.3-eid.2`) is published under its own module path. Code is byte-identical to
  `v0.1.3-eid.2` (commit `f931f72`) apart from `go.mod`, the `pdfpasswd` import, documentation and
  `scripts/changelog.sh`.
- **Why:** Go ignores `replace` directives of dependencies, so consumers of the e-ID Go SDK that did not copy the
  `replace` line built the unpatched upstream v0.1.2. A direct import removes the need for `replace`.
- **Migrate:** import `github.com/gerege-systems/pdf` instead of `github.com/digitorus/pdf` and delete
  `replace github.com/digitorus/pdf => github.com/craftzbay/pdf …`.
- **Verified:** `go build`, `go vet`, `go test ./...`; `git diff f931f72 -- '*.go'` limited to the import path.

## v0.1.3-eid.2 — 2026-10-21 (as github.com/craftzbay/pdf)

- Stop scanning an object stream at its end when `/N` overstates its objects.

## v0.1.3-eid.1 — 2026-10-21 (as github.com/craftzbay/pdf)

- Reject unterminated arrays and strings instead of looping forever; stop following a looping object stream
  `/Extends` chain.
