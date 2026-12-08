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
