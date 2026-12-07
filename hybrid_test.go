package pdf

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Shared e-ID fixtures (testdata/hybrid-xref/README.md, byte-identical to the validator's copy).

func hybridFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "hybrid-xref", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHybridXrefOpen(t *testing.T) {
	for _, name := range []string{"01-hybrid-base.pdf", "02-hybrid-signed-mobile.pdf", "04-hybrid-same-entry.pdf"} {
		t.Run(name, func(t *testing.T) {
			b := hybridFixture(t, name)
			r, err := NewReader(bytes.NewReader(b), int64(len(b)))
			if err != nil {
				t.Fatalf("NewReader: %v", err)
			}
			// 5 is listed only in the /XRefStm stream, as a member of object stream 6.
			if x := r.Xref()[5]; !x.inStream || x.stream != (objptr{6, 0}) {
				t.Fatalf("entry 5: %+v", x)
			}
			if got := r.Resolve(objptr{}, objptr{5, 0}).Key("BaseFont").Name(); got != "Helvetica" {
				t.Fatalf("object 5 BaseFont = %q", got)
			}
			if r.Trailer().Key("Root").Key("Type").Name() != "Catalog" {
				t.Fatal("Root is not the catalog")
			}
		})
	}
}

func TestHybridXrefReject(t *testing.T) {
	for _, name := range []string{
		"03-hybrid-conflict.pdf",
		"05-hybrid-xrefstm-out-of-range.pdf",
		"06-hybrid-xrefstm-not-xref.pdf",
		"09-hybrid-stream-free-hides-older.pdf",
	} {
		t.Run(name, func(t *testing.T) {
			b := hybridFixture(t, name)
			if _, err := NewReader(bytes.NewReader(b), int64(len(b))); err == nil {
				t.Fatal("opened")
			}
		})
	}
}

// The /XRefStm stream dictionary has no key outside hybridStreamKeys: its own /Prev is followed by
// some readers and ignored by others.
func TestHybridXrefStreamKeys(t *testing.T) {
	b := hybridFixture(t, "01-hybrid-base.pdf")
	const dict = "<</Type/XRef/Size 8/W[1 4 2]"
	if bytes.Count(b, []byte(dict)) != 1 {
		t.Fatal("fixture layout changed")
	}
	// Same length: offsets stay valid.
	b = bytes.Replace(b, []byte(dict), []byte("<</Type/XRef/Prev 8/W[1 4 2]"), 1)
	_, err := NewReader(bytes.NewReader(b), int64(len(b)))
	if err == nil || !strings.Contains(err.Error(), "key /Prev") {
		t.Fatalf("err = %v", err)
	}
}
