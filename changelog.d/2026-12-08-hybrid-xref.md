### xref: hybrid-reference PDF (`/XRefStm`) уншилт

- **Өмнө:** classic xref хүснэгтийн trailer-ийн `/XRefStm`-ийг огт уншдаггүй байсан — зөвхөн тэр stream-д бүртгэгдсэн
  (ObjStm доторх) объектууд үл харагдана; e-ID Go SDK-ийн signer Word зэрэг hybrid файлыг хүснэгтийн хагас харагдацаар
  уншина.
- **Одоо:** classic хэсэг бүрийн `/XRefStm` stream-ийг тэр хэсэгт нийлүүлнэ (ISO 32000-1 §7.5.8.4; хүснэгтэд ашиглагдаж
  буй → хүснэгтийнх, үгүй бол stream-ийнх). Алдаа (`NewReader` error): `/XRefStm` файлын гадна / өөрийн эсвэл өөр
  хэсгийн эхлэл / `/Type /XRef` stream биш / хатуу бүтэцгүй (`/W` 3×0…7, `/Index`, өгөгдөл яг дуусна, давхар дугаар,
  төрөл 0/1/2), stream-ийн толинд `Type Size W Index Length Filter DecodeParms`-ээс өөр түлхүүр (жишээ нь өөрийн `/Prev`),
  ижил дугаар хүснэгт ба stream-д өөр мөрөөр ашиглагдах, stream-ийн free мөр хуучин хэсгийн объектыг нуух.
  `/XRefStm`-гүй файлын xref нийлүүлэлт хэвээр (мөрүүдийг ижил дарааллаар хэрэглэнэ). Дүрмүүд нэг газар: `hybrid.go`.
- **Яагаад:** SDK signer e-ID validator-ийн татгалзах hybrid файлд гарын үсэг зурахгүй, validator-ийн хүлээн авах
  файлыг бүтэн харах (ca-eidmongolia-mn `docs/specs/hybrid-xref.md` R1–R4).
- **Хаана:** `hybrid.go`, `read.go` (`readXrefTable`, `readXrefTableData`, `applyXrefRows`), `hybrid_test.go`,
  `testdata/hybrid-xref/` (validator-ийн fixture-ийг байт-ижлээр хуулсан), `.github/workflows/ci.yml` (gofmt жагсаалт).
- **Шалгасан:** PR-ийн CI (`test` 1.18/stable, `fuzz`, `equivalence`, `changelog`); локалд зөвхөн `gofmt -l`.
