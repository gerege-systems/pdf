package pdf

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// Shared e-ID fixtures (testdata/hybrid-xref/README.md, byte-identical to the validator's copy at
// ca-eidmongolia-mn 365324d1). A hybrid file is always read under the validator's xref rules;
// Options.StrictXref applies them to plain files too.

func hybridFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "hybrid-xref", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func openHybrid(b []byte, strict bool) (*Reader, error) {
	return NewReaderOptions(bytes.NewReader(b), int64(len(b)), &Options{StrictXref: strict})
}

// font5 — /BaseFont of object 5 ("" when it cannot be read).
func font5(r *Reader) (name string) {
	defer func() {
		if recover() != nil {
			name = ""
		}
	}()
	return r.Resolve(objptr{}, objptr{5, 0}).Key("BaseFont").Name()
}

var (
	// The validator opens these (README); every other fixture is rejected.
	hybridOpens = map[string]bool{
		"01-hybrid-base.pdf":           true,
		"02-hybrid-signed-mobile.pdf":  true,
		"04-hybrid-same-entry.pdf":     true,
		"07-hybrid-later-modifies.pdf": true,
		"24-plain-valid.pdf":           true,
		"28-hybrid-objstm-gen1.pdf":    true,
	}
	// Plain (no /XRefStm) fixtures: rejected only with StrictXref.
	plainFixtures = map[string]bool{
		"18-plain-inuse-beyond-size.pdf":      true,
		"21-plain-encrypt-older-section.pdf":  true,
		"22-plain-startxref-outside-1024.pdf": true,
		"23-plain-junk-after-eof.pdf":         true,
		"24-plain-valid.pdf":                  true,
		"25-plain-obj0-in-use.pdf":            true,
		"27-plain-subsection-1-free.pdf":      true,
		"30-plain-size-real.pdf":              true,
	}
)

func hybridFixtures(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "hybrid-xref", "*.pdf"))
	if err != nil || len(files) != 30 {
		t.Fatalf("%d fixtures, %v", len(files), err)
	}
	for i, f := range files {
		files[i] = filepath.Base(f)
	}
	return files
}

func TestHybridXrefFixtures(t *testing.T) {
	for _, strict := range []bool{false, true} {
		for _, name := range hybridFixtures(t) {
			if !strict && plainFixtures[name] && !hybridOpens[name] {
				continue // plain file, default mode: read as before
			}
			name, strict := name, strict
			mode := "default"
			if strict {
				mode = "strict"
			}
			t.Run(mode+"/"+name, func(t *testing.T) {
				r, err := openHybrid(hybridFixture(t, name), strict)
				if !hybridOpens[name] {
					if err == nil {
						t.Fatal("opened")
					}
					return
				}
				if err != nil {
					t.Fatalf("open: %v", err)
				}
				switch {
				case name == "24-plain-valid.pdf":
				case name == "28-hybrid-objstm-gen1.pdf":
					// Object stream 6 has generation 1: its members are not read.
					if got := font5(r); got == "Helvetica" {
						t.Fatal("object 5 read from an object stream of generation 1")
					}
				default:
					// 5 is listed only in the /XRefStm stream, as a member of object stream 6.
					if x := r.Xref()[5]; !x.inStream || x.stream != (objptr{6, 0}) {
						t.Fatalf("entry 5: %+v", x)
					}
					if got := font5(r); got != "Helvetica" {
						t.Fatalf("object 5 BaseFont = %q", got)
					}
					if r.Trailer().Key("Root").Key("Type").Name() != "Catalog" {
						t.Fatal("Root is not the catalog")
					}
				}
			})
		}
	}
}
