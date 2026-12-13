package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// Realigned libcef (docs/research/ubisoft-light-client.md §5 step 1, the
// Go port of realign.py in §9). The client's libcef.dll (~190 MB) has
// FileAlignment 0x200 and DYNAMIC_BASE, so Wine can't map its sections
// file-backed and every CEF process gets a private copy. The rewrite puts
// every section's raw data at file offset == RVA with FileAlignment ==
// SectionAlignment == 0x1000, zeroes the Authenticode directory and the
// checksum, points each debug entry's PointerToRawData at its RVA, and
// clears DYNAMIC_BASE, so the DLL loads at its preferred base, file-backed
// and shared. The mapped image is unchanged: realign checks that itself
// before anything replaces the client's file.

const (
	peSectionAlign = 0x1000
	peDynamicBase  = 0x40
	// peMaxHeaders bounds the headers read up front; peMaxImage the
	// rewritten file.
	peMaxHeaders = 64 << 10
	peMaxImage   = 1 << 30
	peDebugEntry = 28
)

var errPE = errors.New("not a PE image this plugin can realign")

func peError(why string) error { return fmt.Errorf("%w: %s", errPE, why) }

// peImage is what realign needs from a PE's headers.
type peImage struct {
	hdr       []byte // the first SizeOfHeaders bytes
	opt       int    // optional header offset
	fileAlign uint32
	headers   uint32 // SizeOfHeaders
	checksum  uint32
	dllChars  uint16
	dirs      int // data directory offset
	ndirs     uint32
	secs      []peSection
}

// peSection is one section header: where it sits in the headers, its RVA,
// virtual size, raw size and raw pointer as the file has them.
type peSection struct {
	at               int
	va, vs, raw, ptr uint32
	span             uint32 // the section's pages: VirtualSize (or raw size) rounded up
}

func alignPage(n uint32) uint32 { return (n + peSectionAlign - 1) &^ (peSectionAlign - 1) }

func le16(b []byte, at int) uint16 { return binary.LittleEndian.Uint16(b[at:]) }
func le32(b []byte, at int) uint32 { return binary.LittleEndian.Uint32(b[at:]) }

// dir is data directory i (RVA, size), zero when the image has none.
func (p *peImage) dir(i int) (uint32, uint32) {
	if uint32(i) >= p.ndirs {
		return 0, 0
	}
	at := p.dirs + 8*i
	return le32(p.hdr, at), le32(p.hdr, at+4)
}

// end is the rewritten file's size: the last raw data, page aligned.
func (p *peImage) end() int64 {
	end := int64(p.secs[0].va)
	for _, s := range p.secs {
		end = max(end, int64(s.va)+int64(alignPage(s.raw)))
	}
	return end
}

// rawSection is the section whose raw data holds [rva, rva+n), or nil.
func (p *peImage) rawSection(rva, n uint32) *peSection {
	for i := range p.secs {
		s := &p.secs[i]
		if rva >= s.va && uint64(rva)+uint64(n) <= uint64(s.va)+uint64(s.raw) {
			return s
		}
	}
	return nil
}

// realigned reports whether the image already has the rewritten layout.
func (p *peImage) realigned() bool {
	if p.fileAlign != peSectionAlign || p.dllChars&peDynamicBase != 0 || p.checksum != 0 {
		return false
	}
	if va, size := p.dir(4); va != 0 || size != 0 {
		return false
	}
	for _, s := range p.secs {
		if s.raw != 0 && (s.ptr != s.va || s.raw%peSectionAlign != 0) {
			return false
		}
	}
	return true
}

// parsePE reads and checks a PE's headers strictly: anything unusual is
// refused rather than rewritten. The section rules are what keeps the
// rewrite exact: page-aligned RVAs in order, no raw data past a section's
// own pages, sections that never overlap, the headers before the first
// section, and a debug directory inside raw data.
func parsePE(r io.ReaderAt, size int64) (*peImage, error) {
	head := make([]byte, min(size, peMaxHeaders))
	if n, err := r.ReadAt(head, 0); n != len(head) {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	if len(head) < 0x40 || head[0] != 'M' || head[1] != 'Z' {
		return nil, peError("no MZ header")
	}
	pe := int(le32(head, 0x3c))
	if pe < 0x40 || pe > len(head)-24 || string(head[pe:pe+4]) != "PE\x00\x00" {
		return nil, peError("no PE signature")
	}
	ns := int(le16(head, pe+6))
	osz := int(le16(head, pe+20))
	opt := pe + 24
	if ns == 0 || ns > 96 {
		return nil, peError("section count")
	}
	if opt+2 > len(head) {
		return nil, peError("optional header size")
	}
	fixed := 96
	switch le16(head, opt) {
	case 0x10b:
	case 0x20b:
		fixed = 112
	default:
		return nil, peError("optional header magic")
	}
	if osz < fixed || opt+osz > len(head) {
		return nil, peError("optional header size")
	}
	p := &peImage{opt: opt, dirs: opt + fixed}
	if le32(head, opt+32) != peSectionAlign {
		return nil, peError("SectionAlignment isn't 0x1000")
	}
	p.fileAlign = le32(head, opt+36)
	if p.fileAlign < 0x200 || p.fileAlign > peSectionAlign || p.fileAlign&(p.fileAlign-1) != 0 {
		return nil, peError("FileAlignment")
	}
	sizeOfImage := le32(head, opt+56)
	p.headers = le32(head, opt+60)
	p.checksum = le32(head, opt+64)
	p.dllChars = le16(head, opt+70)
	p.ndirs = le32(head, p.dirs-4)
	if p.ndirs > 16 || p.dirs+8*int(p.ndirs) > opt+osz {
		return nil, peError("data directories")
	}
	table := opt + osz
	if uint64(table)+40*uint64(ns) > uint64(p.headers) || uint64(p.headers) > uint64(len(head)) {
		return nil, peError("section table outside the headers")
	}
	p.hdr = head[:p.headers]
	for i := 0; i < ns; i++ {
		at := table + 40*i
		s := peSection{at: at, vs: le32(head, at+8), va: le32(head, at+12), raw: le32(head, at+16), ptr: le32(head, at+20)}
		mapped := s.vs
		if mapped == 0 {
			mapped = s.raw
		}
		if mapped > peMaxImage || s.raw > peMaxImage {
			return nil, peError("section size")
		}
		s.span = alignPage(mapped)
		switch {
		case s.va < peSectionAlign || s.va%peSectionAlign != 0:
			return nil, peError("section RVA")
		case s.span == 0:
			return nil, peError("empty section")
		case s.raw > s.span:
			return nil, peError("raw data past the section's pages")
		case s.raw > 0 && uint64(s.ptr)+uint64(s.raw) > uint64(size):
			return nil, peError("raw data past the end of the file")
		case uint64(s.va)+uint64(s.span) > uint64(sizeOfImage):
			return nil, peError("section past SizeOfImage")
		}
		if i > 0 {
			prev := p.secs[i-1]
			if uint64(prev.va)+uint64(prev.span) > uint64(s.va) {
				return nil, peError("sections out of order or overlapping")
			}
		}
		p.secs = append(p.secs, s)
	}
	if p.headers > p.secs[0].va {
		return nil, peError("headers overlap the first section")
	}
	if dva, dsize := p.dir(6); dsize != 0 {
		if dsize%peDebugEntry != 0 || p.rawSection(dva, dsize) == nil {
			return nil, peError("debug directory")
		}
	}
	if p.end() > peMaxImage {
		return nil, peError("image too large")
	}
	return p, nil
}

// patchedHeaders is the rewritten headers, SizeOfHeaders = the first
// section's RVA (zero padded past the original headers).
func (p *peImage) patchedHeaders() []byte {
	out := make([]byte, p.secs[0].va)
	copy(out, p.hdr)
	put32 := func(at int, v uint32) { binary.LittleEndian.PutUint32(out[at:], v) }
	put32(p.opt+36, peSectionAlign)
	put32(p.opt+60, p.secs[0].va)
	put32(p.opt+64, 0)
	if p.ndirs > 4 {
		put32(p.dirs+32, 0)
		put32(p.dirs+36, 0)
	}
	binary.LittleEndian.PutUint16(out[p.opt+70:], p.dllChars&^peDynamicBase)
	for _, s := range p.secs {
		put32(s.at+16, alignPage(s.raw))
		put32(s.at+20, s.va)
	}
	return out
}

// debugPointers are the debug entries' PointerToRawData fields, as RVAs
// (== offsets in the rewritten file), and the value each gets: the entry's
// AddressOfRawData. in reads the original file.
func (p *peImage) debugPointers(in io.ReaderAt) (map[uint32]uint32, error) {
	out := map[uint32]uint32{}
	dva, dsize := p.dir(6)
	if dsize == 0 {
		return out, nil
	}
	s := p.rawSection(dva, dsize)
	entries := make([]byte, dsize)
	if _, err := in.ReadAt(entries, int64(s.ptr)+int64(dva-s.va)); err != nil {
		return nil, err
	}
	for k := uint32(0); k < dsize; k += peDebugEntry {
		out[dva+k+24] = le32(entries, int(k)+20)
	}
	return out, nil
}

// fileTruncater is where realign writes: a file (or a test buffer) that
// reads as zeros wherever nothing was written.
type fileTruncater interface {
	io.WriterAt
	io.ReaderAt
	Truncate(int64) error
}

// realign writes the rewritten image of in (size bytes) to out and checks
// that out maps to the same memory image. It returns out's size.
func realign(in io.ReaderAt, size int64, out fileTruncater) (int64, error) {
	p, err := parsePE(in, size)
	if err != nil {
		return 0, err
	}
	end := p.end()
	if err := out.Truncate(end); err != nil {
		return 0, err
	}
	if _, err := out.WriteAt(p.patchedHeaders(), 0); err != nil {
		return 0, err
	}
	for _, s := range p.secs {
		if s.raw == 0 {
			continue
		}
		if _, err := io.Copy(io.NewOffsetWriter(out, int64(s.va)), io.NewSectionReader(in, int64(s.ptr), int64(s.raw))); err != nil {
			return 0, err
		}
	}
	ptrs, err := p.debugPointers(in)
	if err != nil {
		return 0, err
	}
	for at, v := range ptrs {
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], v)
		if _, err := out.WriteAt(b[:], int64(at)); err != nil {
			return 0, err
		}
	}
	if err := verifyRealign(p, in, out, end, ptrs); err != nil {
		return 0, err
	}
	return end, nil
}

// verifyRealign checks the rewrite: it parses back as realigned with the
// same sections, its headers differ from the original only in the patched
// fields (and are zero past the original headers), and every section's
// mapped bytes equal the original's (raw data, then zeros), apart from the
// debug entries' PointerToRawData.
func verifyRealign(p *peImage, in io.ReaderAt, out io.ReaderAt, end int64, ptrs map[uint32]uint32) error {
	q, err := parsePE(out, end)
	if err != nil {
		return fmt.Errorf("the rewrite doesn't parse back: %w", err)
	}
	if !q.realigned() || len(q.secs) != len(p.secs) || q.headers != p.secs[0].va {
		return errors.New("the rewrite isn't realigned")
	}
	masked := map[int]bool{}
	mask := func(at, n int) {
		for i := 0; i < n; i++ {
			masked[at+i] = true
		}
	}
	mask(p.opt+36, 4)
	mask(p.opt+60, 8)
	mask(p.opt+70, 2)
	if p.ndirs > 4 {
		mask(p.dirs+32, 8)
	}
	for i, s := range p.secs {
		t := q.secs[i]
		if t.va != s.va || t.vs != s.vs || t.ptr != s.va || t.raw != alignPage(s.raw) {
			return errors.New("the rewrite's sections moved")
		}
		mask(s.at+16, 8)
	}
	for i, b := range p.hdr {
		if !masked[i] && q.hdr[i] != b {
			return fmt.Errorf("the rewrite's headers differ at %#x", i)
		}
	}
	if q.dllChars != p.dllChars&^peDynamicBase {
		return errors.New("the rewrite's DllCharacteristics")
	}
	if !allZero(q.hdr[p.headers:]) {
		return errors.New("the rewrite's header padding isn't zero")
	}
	for _, s := range p.secs {
		if err := sameBytes(in, int64(s.ptr), out, int64(s.va), int64(s.raw), s.va, ptrs); err != nil {
			return err
		}
		pad := make([]byte, alignPage(s.raw)-s.raw)
		if len(pad) == 0 {
			continue
		}
		if _, err := out.ReadAt(pad, int64(s.va)+int64(s.raw)); err != nil {
			return err
		}
		if !allZero(pad) {
			return errors.New("the rewrite's section padding isn't zero")
		}
	}
	return nil
}

// sameBytes compares n bytes of a at ao with b at bo, chunk by chunk,
// except the debug pointer fields (keyed by RVA; rva is bo's RVA), which
// must hold their new value instead.
func sameBytes(a io.ReaderAt, ao int64, b io.ReaderAt, bo, n int64, rva uint32, ptrs map[uint32]uint32) error {
	for at, v := range ptrs {
		if int64(at) >= int64(rva) && int64(at)+4 <= int64(rva)+n {
			var got [4]byte
			if _, err := b.ReadAt(got[:], bo+int64(at)-int64(rva)); err != nil {
				return err
			}
			if le32(got[:], 0) != v {
				return fmt.Errorf("the rewrite's debug entry at %#x", at)
			}
		}
	}
	const chunk = 1 << 20
	x, y := make([]byte, chunk), make([]byte, chunk)
	for done := int64(0); done < n; done += chunk {
		m := min(chunk, n-done)
		if _, err := a.ReadAt(x[:m], ao+done); err != nil {
			return err
		}
		if _, err := b.ReadAt(y[:m], bo+done); err != nil {
			return err
		}
		for at := range ptrs {
			for i := int64(0); i < 4; i++ {
				if off := int64(at) + i - int64(rva) - done; off >= 0 && off < m {
					y[off] = x[off]
				}
			}
		}
		if !bytes.Equal(x[:m], y[:m]) {
			return fmt.Errorf("the rewrite's section at %#x differs", rva)
		}
	}
	return nil
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// libcefState records the client's stock libcef and Platypus's rewrite of
// it, by SHA-256, next to the DLL.
type libcefState struct {
	Stock     string `json:"stock"`
	Realigned string `json:"realigned"`
}

// prepareLibcef makes the client's libcef.dll the realigned one (only
// while the client isn't running; the caller checks). The stock DLL is kept
// as libcef.dll.platypus-stock. Each start checks the DLL's hash: a DLL the
// client replaced (a self-update) is backed up and realigned again. A
// failed realign leaves (or puts back) the stock DLL. It reports what it
// did, for the log.
func prepareLibcef(clientDir string) (string, error) {
	dll := pyJoin(clientDir, "libcef.dll")
	stock := dll + ".platypus-stock"
	statePath := dll + ".platypus-state"
	cur, err := sha256File(dll)
	if err != nil {
		return "", err
	}
	var st libcefState
	if data, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(data, &st)
	}
	if cur == st.Realigned {
		return "libcef already realigned", nil
	}
	f, err := os.Open(dll)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	p, perr := parsePE(f, fi.Size())
	if perr == nil && p.realigned() {
		// Platypus's own rewrite whose record was lost: keep it.
		st.Realigned = cur
		return "libcef already realigned", saveLibcefState(statePath, st)
	}
	if perr != nil {
		return "", restoreStock(dll, stock, st, cur, perr)
	}
	if err := copyAtomic(dll, stock, fi.Mode().Perm()); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(clientDir, "libcef.dll.platypus-tmp.*")
	if err != nil {
		return "", err
	}
	_, err = realign(f, fi.Size(), tmp)
	if err == nil {
		err = tmp.Chmod(fi.Mode().Perm())
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	var sum string
	if err == nil {
		sum, err = sha256File(tmp.Name())
	}
	if err == nil {
		err = os.Rename(tmp.Name(), dll)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	what := "libcef realigned"
	if st.Stock != "" && st.Stock != cur {
		what = "libcef replaced by the client; realigned again"
	}
	return what, saveLibcefState(statePath, libcefState{Stock: cur, Realigned: sum})
}

// restoreStock puts the stock backup back when the DLL in place can't be
// realigned and isn't the stock one, then returns the realign error.
func restoreStock(dll, stock string, st libcefState, cur string, why error) error {
	if st.Stock == "" || cur == st.Stock {
		return why
	}
	if sum, err := sha256File(stock); err != nil || sum != st.Stock {
		return why
	}
	if err := copyAtomic(stock, dll, 0o644); err != nil {
		return fmt.Errorf("%v; restoring the stock libcef failed: %w", why, err)
	}
	return fmt.Errorf("%w (the stock libcef is back)", why)
}

func saveLibcefState(path string, st libcefState) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writeAtomic(path, data, 0o644)
}

// copyAtomic copies src to dst through a temp file renamed over dst.
func copyAtomic(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(pyDir(dst), pyBase(dst)+".platypus-tmp.*")
	if err != nil {
		return err
	}
	_, err = io.Copy(tmp, in)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), dst)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}
