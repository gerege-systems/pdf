// Command equiv prints what github.com/gerege-systems/pdf reads from one PDF: the trailer, every
// cross-reference entry resolved (streams as decoded length and SHA-256), and the page count and
// text of each page. CI builds it against v0.1.4 and against the change under review and
// requires byte-identical output for every PDF of the e-ID SDK corpus (.github/workflows/ci.yml).
//
// Failures are printed without their message — "panic", "open failed", "decode failed": v0.1.4
// failed some malformed inputs with a runtime error where later versions report a parse error,
// and v0.1.5 rejects out-of-range predictor and cross-reference parameters up front (a panic or
// an open error) where v0.1.4 failed later (a read error) or ran out of memory.
package main

import (
	"bufio"
	"crypto/sha256"
	"fmt"
	"io"
	"io/ioutil"
	"os"

	"github.com/gerege-systems/pdf"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: equiv file.pdf")
		os.Exit(2)
	}
	data, err := ioutil.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	w := bufio.NewWriter(os.Stdout)
	defer w.Flush()
	sum := sha256.Sum256(data)
	fmt.Fprintf(w, "file %x %d\n", sum, len(data))

	var r *pdf.Reader
	open := try(func() string {
		var err error
		r, err = pdf.NewReader(bytesReaderAt(data), int64(len(data)))
		if err != nil {
			r = nil
			return "failed"
		}
		return "ok"
	})
	if open == "panic" {
		open = "failed"
	}
	fmt.Fprintf(w, "open %s\n", open)
	if r == nil {
		return
	}
	fmt.Fprintf(w, "trailer %s\n", try(func() string { return r.Trailer().String() }))
	xs := r.Xref()
	for i := range xs {
		p := xs[i].Ptr()
		fmt.Fprintf(w, "obj %d %d %d %s\n", i, p.GetID(), p.GetGen(), try(func() string {
			v := r.Resolve(p, p)
			s := v.String()
			if v.Kind() == pdf.Stream {
				s += " " + decode(func() string {
					h := sha256.New()
					n, err := io.Copy(h, v.Reader())
					if err != nil {
						return "decode failed"
					}
					return fmt.Sprintf("decoded %d %x", n, h.Sum(nil))
				})
			}
			return s
		}))
	}
	n := 0
	fmt.Fprintf(w, "pages %s\n", try(func() string { n = r.NumPage(); return fmt.Sprint(n) }))
	for i := 1; i <= n; i++ {
		fmt.Fprintf(w, "page %d %s\n", i, try(func() string {
			h := sha256.New()
			c := r.Page(i).Content()
			for _, t := range c.Text {
				fmt.Fprintf(h, "%s %v %v %q\n", t.Font, t.X, t.Y, t.S)
			}
			return fmt.Sprintf("%d texts %x, %d rects", len(c.Text), h.Sum(nil), len(c.Rect))
		}))
	}
}

// try returns f's result, or "panic" if it panicked.
func try(f func() string) (s string) {
	defer func() {
		if recover() != nil {
			s = "panic"
		}
	}()
	return f()
}

type bytesReaderAt []byte

func (b bytesReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative offset")
	}
	if off >= int64(len(b)) {
		return 0, io.EOF
	}
	n := copy(p, b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// decode is try with a panic reported as a decode failure.
func decode(f func() string) string {
	if s := try(f); s != "panic" {
		return s
	}
	return "decode failed"
}
