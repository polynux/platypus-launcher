package main

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The realign port (docs/research/ubisoft-light-client.md §5 step 1, §9
// realign.py) on a small synthetic PE32 built here: three sections with raw
// data at FileAlignment 0x200 offsets (one with zero fill past its raw
// data), a .bss with no raw data, an Authenticode blob past the last
// section, a checksum, DYNAMIC_BASE, and a debug directory. Go's debug/pe
// is the independent reader the differential uses.

// memFile is an in-memory fileTruncater: zeros wherever nothing was written.
type memFile struct{ b []byte }

func (m *memFile) Truncate(n int64) error {
	if n < int64(len(m.b)) {
		m.b = m.b[:n]
	} else {
		m.b = append(m.b, make([]byte, n-int64(len(m.b)))...)
	}
	return nil
}

func (m *memFile) WriteAt(p []byte, off int64) (int, error) {
	if end := off + int64(len(p)); end > int64(len(m.b)) {
		m.b = append(m.b, make([]byte, end-int64(len(m.b)))...)
	}
	return copy(m.b[off:], p), nil
}

func (m *memFile) ReadAt(p []byte, off int64) (int, error) {
	return bytes.NewReader(m.b).ReadAt(p, off)
}

const (
	testPE      = 0x80
	testOpt     = testPE + 24
	testDirs    = testOpt + 96
	testSecs    = testOpt + 224
	testDebug   = 0x3100 // RVA of the debug directory, inside .rdata
	testCert    = 0x2200 // file offset of the Authenticode blob
	testCertLen = 0x100
)

type testSection struct {
	name             string
	va, vs, raw, ptr uint32
}

var testSections = []testSection{
	{".text", 0x1000, 0x1234, 0x1400, 0x400},
	{".rdata", 0x3000, 0x0800, 0x0800, 0x1800},
	{".data", 0x4000, 0x2000, 0x0200, 0x2000},
	{".bss", 0x6000, 0x1000, 0, 0},
}

// syntheticPE is a PE32 DLL as the client's libcef is laid out (smaller).
func syntheticPE() []byte {
	b := make([]byte, testCert+testCertLen)
	put16 := func(at int, v uint16) { binary.LittleEndian.PutUint16(b[at:], v) }
	put32 := func(at int, v uint32) { binary.LittleEndian.PutUint32(b[at:], v) }
	// Section bytes first (deterministic noise), so the headers overwrite
	// nothing they shouldn't.
	seed := uint32(2463534242)
	for i := 0x400; i < len(b); i++ {
		seed ^= seed << 13
		seed ^= seed >> 17
		seed ^= seed << 5
		b[i] = byte(seed)
	}
	for i := 0; i < 0x400; i++ {
		b[i] = 0
	}
	copy(b, "MZ")
	put32(0x3c, testPE)
	copy(b[testPE:], "PE\x00\x00")
	put16(testPE+4, 0x14c) // i386
	put16(testPE+6, uint16(len(testSections)))
	put16(testPE+20, 224)
	put16(testPE+22, 0x2102)
	put16(testOpt, 0x10b)
	put32(testOpt+16, 0x1010)     // AddressOfEntryPoint
	put32(testOpt+28, 0x10000000) // ImageBase
	put32(testOpt+32, 0x1000)     // SectionAlignment
	put32(testOpt+36, 0x200)      // FileAlignment
	put32(testOpt+56, 0x7000)     // SizeOfImage
	put32(testOpt+60, 0x400)      // SizeOfHeaders
	put32(testOpt+64, 0x1a2b3c)   // CheckSum
	put16(testOpt+68, 2)
	put16(testOpt+70, 0x4140) // DYNAMIC_BASE | NX_COMPAT | GUARD_CF
	put32(testOpt+92, 16)
	put32(testDirs+8*4, testCert)
	put32(testDirs+8*4+4, testCertLen)
	put32(testDirs+8*6, testDebug)
	put32(testDirs+8*6+4, 2*peDebugEntry)
	for i, s := range testSections {
		at := testSecs + 40*i
		copy(b[at:at+8], s.name)
		put32(at+8, s.vs)
		put32(at+12, s.va)
		put32(at+16, s.raw)
		put32(at+20, s.ptr)
		put32(at+36, 0x40000040)
	}
	// Two debug entries in .rdata: AddressOfRawData (RVA) and
	// PointerToRawData (its file offset in the original layout).
	debugFile := 0x1800 + (testDebug - 0x3000)
	for k, rva := range []uint32{0x3200, 0x3300} {
		e := debugFile + peDebugEntry*k
		for i := 0; i < peDebugEntry; i++ {
			b[e+i] = 0
		}
		put32(e+12, 2)  // CODEVIEW
		put32(e+16, 64) // SizeOfData
		put32(e+20, rva)
		put32(e+24, 0x1800+(rva-0x3000))
	}
	return b
}

// mappedImage is the memory image a loader maps from a PE, read with
// debug/pe: the headers (SizeOfHeaders bytes), then each section's raw data
// at its RVA, zero filled.
func mappedImage(t *testing.T, data []byte) []byte {
	t.Helper()
	f, err := pe.NewFile(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("debug/pe: %v", err)
	}
	oh, ok := f.OptionalHeader.(*pe.OptionalHeader32)
	if !ok {
		t.Fatal("not PE32")
	}
	img := make([]byte, oh.SizeOfImage)
	copy(img, data[:oh.SizeOfHeaders])
	for _, s := range f.Sections {
		n := min(s.Size, alignPage(s.VirtualSize))
		copy(img[s.VirtualAddress:], data[s.Offset:s.Offset+n])
	}
	return img
}

func realignBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	out := &memFile{}
	n, err := realign(bytes.NewReader(data), int64(len(data)), out)
	if err != nil {
		t.Fatalf("realign: %v", err)
	}
	if n != int64(len(out.b)) {
		t.Fatalf("realign size %d, file %d", n, len(out.b))
	}
	return out.b
}

// The rewrite maps to the same memory image as the original; only the
// fields it means to change differ, and they hold what §5 says.
func TestRealignKeepsTheMappedImage(t *testing.T) {
	in := syntheticPE()
	out := realignBytes(t, in)

	f, err := pe.NewFile(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("debug/pe on the rewrite: %v", err)
	}
	oh := f.OptionalHeader.(*pe.OptionalHeader32)
	if oh.FileAlignment != 0x1000 || oh.SectionAlignment != 0x1000 {
		t.Errorf("alignment = %#x/%#x, want 0x1000/0x1000", oh.FileAlignment, oh.SectionAlignment)
	}
	if oh.SizeOfHeaders != 0x1000 {
		t.Errorf("SizeOfHeaders = %#x, want the first section's RVA", oh.SizeOfHeaders)
	}
	if oh.CheckSum != 0 {
		t.Errorf("CheckSum = %#x, want 0", oh.CheckSum)
	}
	if oh.DllCharacteristics != 0x4100 {
		t.Errorf("DllCharacteristics = %#x, want 0x4100 (DYNAMIC_BASE cleared)", oh.DllCharacteristics)
	}
	if d := oh.DataDirectory[4]; d.VirtualAddress != 0 || d.Size != 0 {
		t.Errorf("security directory = %+v, want zeroed", d)
	}
	if oh.ImageBase != 0x10000000 {
		t.Errorf("ImageBase = %#x", oh.ImageBase)
	}
	for i, s := range f.Sections {
		want := testSections[i]
		if s.Offset != s.VirtualAddress && s.Size != 0 {
			t.Errorf("%s at file %#x, want its RVA %#x", s.Name, s.Offset, s.VirtualAddress)
		}
		if s.Size != alignPage(want.raw) {
			t.Errorf("%s SizeOfRawData = %#x, want %#x", s.Name, s.Size, alignPage(want.raw))
		}
	}
	// Like realign.py, the file ends at the last section's RVA plus its
	// page-aligned raw size (.bss, with none, at 0x6000); the Authenticode
	// blob that lay past the sections is gone.
	if len(out) != 0x6000 || bytes.Contains(out, in[testCert:testCert+testCertLen]) {
		t.Errorf("file = %#x bytes, want 0x6000 without the Authenticode blob", len(out))
	}
	for k := 0; k < 2; k++ {
		e := testDebug + peDebugEntry*k
		if got, want := le32(out, e+24), le32(out, e+20); got != want {
			t.Errorf("debug entry %d PointerToRawData = %#x, want AddressOfRawData %#x", k, got, want)
		}
	}

	// The differential: put back the fields the rewrite changes on purpose,
	// and the two memory images must be identical byte for byte.
	before, after := mappedImage(t, in), mappedImage(t, out)
	if len(before) != len(after) {
		t.Fatalf("image sizes %#x vs %#x", len(before), len(after))
	}
	restore := func(at, n int) { copy(after[at:at+n], before[at:at+n]) }
	restore(testOpt+36, 4)
	restore(testOpt+60, 8)
	restore(testOpt+70, 2)
	restore(testDirs+32, 8)
	for i := range testSections {
		restore(testSecs+40*i+16, 8)
	}
	for k := 0; k < 2; k++ {
		restore(testDebug+peDebugEntry*k+24, 4)
	}
	if !bytes.Equal(before, after) {
		for i := range before {
			if before[i] != after[i] {
				t.Fatalf("memory images differ first at %#x: %#x vs %#x", i, before[i], after[i])
			}
		}
	}

	// Realigning the rewrite changes nothing (it is recognised as done).
	p, err := parsePE(bytes.NewReader(out), int64(len(out)))
	if err != nil || !p.realigned() {
		t.Fatalf("the rewrite doesn't read as realigned: %v", err)
	}
	if again := realignBytes(t, out); !bytes.Equal(again, out) {
		t.Error("realigning twice changed the file")
	}
}

// Unusual layouts are refused, never rewritten.
func TestRealignRefusesUnusualImages(t *testing.T) {
	cases := map[string]func(b []byte){
		"no MZ":              func(b []byte) { b[0] = 'X' },
		"no PE signature":    func(b []byte) { b[testPE] = 'X' },
		"section alignment":  func(b []byte) { binary.LittleEndian.PutUint32(b[testOpt+32:], 0x2000) },
		"file alignment":     func(b []byte) { binary.LittleEndian.PutUint32(b[testOpt+36:], 0x300) },
		"raw past pages":     func(b []byte) { binary.LittleEndian.PutUint32(b[testSecs+16:], 0x3000) },
		"overlap":            func(b []byte) { binary.LittleEndian.PutUint32(b[testSecs+40+12:], 0x2000) },
		"unaligned RVA":      func(b []byte) { binary.LittleEndian.PutUint32(b[testSecs+12:], 0x1100) },
		"raw past EOF":       func(b []byte) { binary.LittleEndian.PutUint32(b[testSecs+40+20:], 0x2200) },
		"debug outside raw":  func(b []byte) { binary.LittleEndian.PutUint32(b[testDirs+48:], 0x6000) },
		"debug size":         func(b []byte) { binary.LittleEndian.PutUint32(b[testDirs+52:], 30) },
		"no sections":        func(b []byte) { binary.LittleEndian.PutUint16(b[testPE+6:], 0) },
		"past SizeOfImage":   func(b []byte) { binary.LittleEndian.PutUint32(b[testOpt+56:], 0x6000) },
		"headers too large":  func(b []byte) { binary.LittleEndian.PutUint32(b[testOpt+60:], 0x2000) },
		"optional too small": func(b []byte) { binary.LittleEndian.PutUint16(b[testPE+20:], 64) },
	}
	for name, mutate := range cases {
		b := syntheticPE()
		mutate(b)
		if _, err := realign(bytes.NewReader(b), int64(len(b)), &memFile{}); err == nil {
			t.Errorf("%s: realigned, want a refusal", name)
		}
	}
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The client folder's libcef: realigned once with the stock DLL kept,
// recognised as done at the next start, realigned again after the client
// replaced it, and put back to stock when the DLL in place can't be
// realigned.
func TestPrepareLibcef(t *testing.T) {
	dir := t.TempDir()
	dll := filepath.Join(dir, "libcef.dll")
	stock := syntheticPE()
	writeFile(t, dll, stock)

	what, err := prepareLibcef(dir)
	if err != nil || what != "libcef realigned" {
		t.Fatalf("first prepare = %q, %v", what, err)
	}
	realigned := readFile(t, dll)
	if !bytes.Equal(realigned, realignBytes(t, stock)) {
		t.Fatal("libcef.dll isn't the rewrite of the stock DLL")
	}
	if !bytes.Equal(readFile(t, dll+".platypus-stock"), stock) {
		t.Fatal("the stock backup isn't the client's DLL")
	}
	if what, err := prepareLibcef(dir); err != nil || what != "libcef already realigned" {
		t.Fatalf("second prepare = %q, %v", what, err)
	}

	// The client self-updated and replaced libcef with a new stock build.
	updated := syntheticPE()
	updated[0x500] ^= 0xff
	writeFile(t, dll, updated)
	if what, err := prepareLibcef(dir); err != nil || !strings.Contains(what, "replaced by the client") {
		t.Fatalf("prepare after an update = %q, %v", what, err)
	}
	if !bytes.Equal(readFile(t, dll+".platypus-stock"), updated) {
		t.Fatal("the backup isn't the client's new stock DLL")
	}
	if !bytes.Equal(readFile(t, dll), realignBytes(t, updated)) {
		t.Fatal("the new stock DLL wasn't realigned")
	}

	// A DLL that can't be realigned: the stock backup goes back in place.
	writeFile(t, dll, []byte("garbage"))
	if _, err := prepareLibcef(dir); err == nil || !strings.Contains(err.Error(), "stock libcef is back") {
		t.Fatalf("prepare on garbage = %v, want the stock DLL restored", err)
	}
	if !bytes.Equal(readFile(t, dll), updated) {
		t.Fatal("the stock DLL wasn't restored")
	}
	leftovers, _ := filepath.Glob(filepath.Join(dir, "*.platypus-tmp.*"))
	if len(leftovers) != 0 {
		t.Fatalf("temp files left: %v", leftovers)
	}
}

// A first DLL that can't be realigned stays as it is.
func TestPrepareLibcefLeavesAnUnknownDLL(t *testing.T) {
	dir := t.TempDir()
	dll := filepath.Join(dir, "libcef.dll")
	odd := syntheticPE()
	binary.LittleEndian.PutUint32(odd[testOpt+36:], 0x300)
	writeFile(t, dll, odd)
	if _, err := prepareLibcef(dir); err == nil {
		t.Fatal("an odd DLL was realigned")
	}
	if !bytes.Equal(readFile(t, dll), odd) {
		t.Fatal("the DLL changed")
	}
	if _, err := os.Stat(dll + ".platypus-stock"); err == nil {
		t.Fatal("a backup was made of a DLL that wasn't rewritten")
	}
}

// Garbage is refused without a panic; whatever realigns maps to the same
// image (realign checks that itself before it answers).
func FuzzRealign(f *testing.F) {
	f.Add(syntheticPE())
	f.Add([]byte("MZ"))
	f.Add(syntheticPE()[:0x400])
	f.Fuzz(func(t *testing.T, data []byte) {
		// The output is in memory here: skip images past 16 MiB (a sparse
		// temp file on disk holds them in the plugin).
		if p, err := parsePE(bytes.NewReader(data), int64(len(data))); err == nil && p.end() > 16<<20 {
			return
		}
		out := &memFile{}
		n, err := realign(bytes.NewReader(data), int64(len(data)), out)
		if err != nil {
			return
		}
		if n != int64(len(out.b)) {
			t.Fatalf("size %d, file %d", n, len(out.b))
		}
		p, err := parsePE(bytes.NewReader(out.b), n)
		if err != nil || !p.realigned() {
			t.Fatalf("a realigned file doesn't parse back as realigned: %v", err)
		}
	})
}
