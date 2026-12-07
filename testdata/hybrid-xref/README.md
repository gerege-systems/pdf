# hybrid-xref fixtures

Shared, byte-exact fixtures for hybrid-reference PDFs (classic xref table whose trailer has `/XRefStm`,
ISO 32000-1 §7.5.8.4). Rules: `docs/specs/hybrid-xref.md`. Every SDK port copies these files unchanged and
asserts the outcomes below. `gen.py` documents how they were built (deterministic; `python3 -I gen.py` in this
directory). No real CMS: signatures are placeholders, the tests work at the xref/revision level.

Base layout (01): objects 1 Catalog, 2 Pages, 3 Page, 4 content stream in the table; 5 (font dict) inside
ObjStm 6; 6 and the xref stream 7 are listed only in the `/XRefStm` stream; the table marks 5, 6, 7 free.
Length 805 bytes.

| File | Expected | Rule |
|---|---|---|
| `01-hybrid-base.pdf` | opens; object 5 = Helvetica font from ObjStm 6 | R1, R3 |
| `02-hybrid-signed-mobile.pdf` | opens; changes after byte 805 = signatures only (1 signature). ByteRange `[0 942 1008 529]`, file length 1537 | R6 — exact shape of iOS/Android `PdfIncremental.finish` on a hybrid base |
| `03-hybrid-conflict.pdf` | reject (syntax): 5 in use in the table (direct Courier) and in the stream (ObjStm 6) | R2 |
| `04-hybrid-same-entry.pdf` | opens: 4 in use in both with the identical entry | R2 |
| `05-hybrid-xrefstm-out-of-range.pdf` | reject (syntax): `/XRefStm 99999999` | R1 |
| `06-hybrid-xrefstm-not-xref.pdf` | reject (syntax): `/XRefStm` points at the content stream, not `/Type /XRef` | R1 |
| `07-hybrid-later-modifies.pdf` | 02 + a later hybrid section whose stream alone replaces object 4: modification (not signatures-only) relative to byte 1537 | R5 |
| `08-hybrid-later-xrefstm-into-signed.pdf` | 02 + a later section whose `/XRefStm` points back to the signed base stream: reject / modification relative to byte 1537 | R1, R5 |
| `09-hybrid-stream-free-hides-older.pdf` | reject (syntax): a later hybrid stream marks 4 free (table silent) while the older section has 4 in use | R4 |
