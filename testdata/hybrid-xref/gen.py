#!/usr/bin/env python3
"""Regenerates the hybrid-xref fixtures (docs/specs/hybrid-xref.md). Deterministic: no time, no randomness.

Run from this directory: python3 -I gen.py. The .pdf files are the contract; this script only documents how
they were built. Keep the output byte-identical when editing (other SDKs copy the files).
"""
import struct

HEADER = b"%PDF-1.7\n%\xe2\xe3\xcf\xd3\n"


def obj(num, body):
    return b"%d 0 obj\n%s\nendobj\n" % (num, body)


def stream(dict_, data):
    return b"<<%s/Length %d>>\nstream\n%s\nendstream" % (dict_, len(data), data)


def xref_stream(num, size, rows, extra=b""):
    """rows: list of (objnum, type, f2, f3); W [1 4 2], unfiltered, one /Index pair per row."""
    index = b" ".join(b"%d 1" % r[0] for r in rows)
    data = b"".join(struct.pack(">BIH", r[1], r[2], r[3]) for r in rows)
    return obj(num, stream(b"/Type/XRef/Size %d/W[1 4 2]/Index[%s]%s" % (size, index, extra), data))


def table(rows):
    """rows: list of (objnum, offset, gen, 'n'|'f'); one subsection per row, 20-byte rows (SP LF)."""
    out = b"xref\n"
    for num, off, gen, kind in rows:
        out += b"%d 1\n%010d %05d %s \n" % (num, off, gen, kind.encode())
    return out


def tail(trailer, xref_at):
    return b"trailer\n<<%s>>\nstartxref\n%d\n%%%%EOF\n" % (trailer, xref_at)


# ── 01 hybrid-base.pdf ────────────────────────────────────────────────────────────────────────────────
# Word-style hybrid: 1 Catalog, 2 Pages, 3 Page, 4 content (table); 5 font dict inside ObjStm 6; 6 and the
# xref stream 7 listed ONLY in the /XRefStm stream; the table marks 5, 6, 7 free.
def base(conflict=False, same=False, xrefstm=None, stm_target_content=False):
    b = bytearray(HEADER)
    offs = {}

    def put(num, body):
        offs[num] = len(b)
        b.extend(obj(num, body))

    put(1, b"<</Type/Catalog/Pages 2 0 R>>")
    put(2, b"<</Type/Pages/Count 1/Kids[3 0 R]>>")
    put(3, b"<</Type/Page/Parent 2 0 R/MediaBox[0 0 612 792]/Resources<</Font<</F1 5 0 R>>>>/Contents 4 0 R>>")
    put(4, stream(b"", b"BT /F1 12 Tf 72 720 Td (signed) Tj ET"))
    members = b"<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>"
    head = b"5 0 "
    put(6, stream(b"/Type/ObjStm/N 1/First %d" % len(head), head + members))
    if conflict:
        # A direct object 5 that a pre-1.5 reader would use (table 'n'), while the stream says "ObjStm 6".
        put(5, b"<</Type/Font/Subtype/Type1/BaseFont/Courier>>")
    xs = len(b)
    rows = [(5, 2, 6, 0), (6, 1, offs[6], 0), (7, 1, xs, 0)]
    if same:
        rows.append((4, 1, offs[4], 0))  # identical to the table row: allowed
    b.extend(xref_stream(7, 8, rows))
    x = len(b)
    trows = [(0, 0, 65535, "f"), (1, offs[1], 0, "n"), (2, offs[2], 0, "n"), (3, offs[3], 0, "n"), (4, offs[4], 0, "n")]
    trows += [(5, offs[5], 0, "n") if conflict else (5, 0, 1, "f"), (6, 0, 1, "f"), (7, 0, 1, "f")]
    b.extend(table(trows))
    stm = xrefstm if xrefstm is not None else (offs[4] if stm_target_content else xs)
    b.extend(tail(b"/Size 8/Root 1 0 R/XRefStm %d" % stm, x))
    return bytes(b), x, xs


# ── 02 mobile signature update (iOS/Android PdfIncremental.finish on a classic-latest base) ───────────────
# Shape: base + "\n"; each object "\nN 0 obj\n…\nendobj\n"; "\n" + classic table (CRLF rows, one subsection per
# run) + trailer "<< /Size N /Root R 0 R /Prev P >>" — no /XRefStm carried forward, new Catalog number.
def mobile_sign(doc, prev, first_id=8):
    out = bytearray(doc)
    out += b"\n"
    entries = []
    sig, widget, cat = first_id, first_id + 1, first_id + 2

    def write(num, body):
        out.extend(b"\n")
        entries.append((num, len(out)))
        out.extend(b"%d 0 obj\n" % num + body + b"\nendobj\n")

    contents = b"<" + b"0" * 64 + b">"
    sig_body = b"<< /Type /Sig /Filter /Adobe.PPKLite /SubFilter /ETSI.CAdES.detached /ByteRange [0 AAAAAAAAAA BBBBBBBBBB CCCCCCCCCC] /Contents " + contents + b" >>"
    write(sig, sig_body)
    write(widget, b"<< /Type /Annot /Subtype /Widget /FT /Sig /T (Signature 1) /V %d 0 R /P 3 0 R /F 132 /Rect [0 0 0 0] >>" % sig)
    write(3, b"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R /Annots [%d 0 R] >>" % widget)
    write(cat, b"<< /Type /Catalog /Pages 2 0 R /AcroForm << /Fields [%d 0 R] /SigFlags 3 >> >>" % widget)
    out += b"\n"
    x = len(out)
    entries.sort()
    out += b"xref\n"
    runs = []
    for num, off in entries:
        if runs and num == runs[-1][-1][0] + 1:
            runs[-1].append((num, off))
        else:
            runs.append([(num, off)])
    for run in runs:
        out += b"%d %d\n" % (run[0][0], len(run))
        for _, off in run:
            out += b"%010d 00000 n\r\n" % off
    out += b"trailer\n<< /Size %d /Root %d 0 R /Prev %d >>\nstartxref\n%d\n%%%%EOF\n" % (cat + 1, cat, prev, x)
    # ByteRange over the final file; the placeholder has the same width as the digits.
    c_at = out.index(contents)
    a, bb = c_at, c_at + len(contents)
    c = len(out) - bb
    for ph, val in ((b"AAAAAAAAAA", a), (b"BBBBBBBBBB", bb), (b"CCCCCCCCCC", c)):
        out = out.replace(ph, b"%010d" % val, 1)
    return bytes(out), x


# ── later hybrid section (classic table with /XRefStm) appended after a signed file ──────────────────────
def later_hybrid(doc, prev, size, objs, stm_rows_extra=(), table_rows=(), xrefstm_at=None, stm_num=None):
    """objs: {num: body}, listed ONLY in the new xref stream (type 1), table carries table_rows."""
    out = bytearray(doc)
    out += b"\n"
    offs = {}
    for num in sorted(objs):
        offs[num] = len(out)
        out += obj(num, objs[num])
    stm_num = stm_num or size
    xs = len(out)
    rows = [(n, 1, offs[n], 0) for n in sorted(offs)] + [(stm_num, 1, xs, 0)] + list(stm_rows_extra)
    new_size = max([size, stm_num + 1] + [r[0] + 1 for r in rows])
    out += xref_stream(stm_num, new_size, rows)
    x = len(out)
    out += table(table_rows) if table_rows else b"xref\n"
    at = xs if xrefstm_at is None else xrefstm_at
    out += tail(b"/Size %d/Root 1 0 R/Prev %d/XRefStm %d" % (new_size, prev, at), x)
    return bytes(out)


def main():
    files = {}
    b, bx, bxs = base()
    files["01-hybrid-base.pdf"] = b
    files["02-hybrid-signed-mobile.pdf"], sx = mobile_sign(b, bx)
    files["03-hybrid-conflict.pdf"] = base(conflict=True)[0]
    files["04-hybrid-same-entry.pdf"] = base(same=True)[0]
    files["05-hybrid-xrefstm-out-of-range.pdf"] = base(xrefstm=99999999)[0]
    files["06-hybrid-xrefstm-not-xref.pdf"] = base(stm_target_content=True)[0]
    signed = files["02-hybrid-signed-mobile.pdf"]
    # 07: after the signature, a hybrid section replaces the page content 4 via its xref stream only.
    files["07-hybrid-later-modifies.pdf"] = later_hybrid(
        signed, sx, 11, {4: stream(b"", b"BT /F1 12 Tf 72 720 Td (forged) Tj ET")})
    # 08: after the signature, a hybrid section whose /XRefStm points back to the signed base xref stream.
    files["08-hybrid-later-xrefstm-into-signed.pdf"] = later_hybrid(signed, sx, 11, {}, xrefstm_at=bxs, stm_num=11)
    # 09: hybrid section whose stream marks 4 free (table silent) while the older section has 4 in use.
    files["09-hybrid-stream-free-hides-older.pdf"] = later_hybrid(b, bx, 8, {}, stm_rows_extra=[(4, 0, 0, 0)])
    for name, data in files.items():
        with open(name, "wb") as f:
            f.write(data)
        print(name, len(data))
    print("signed-range-end", len(signed))
    print("base-end", len(b))


if __name__ == "__main__":
    main()
