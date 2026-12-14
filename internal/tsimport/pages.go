package tsimport

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/fnv"
	"io"
)

// bbolt reads a database through a memory map, so a damaged one sends it past
// the end of the map. On Windows that can end the whole program in a way Go
// cannot recover from. These read the pages from the file, checking every
// place the file points to.
//
// The format: pages of one size, each a header (id, flags, count, overflow)
// with count elements, which say where their keys and values are from their
// own start. Pages 0 and 1 hold the two latest states ("meta"), of which the
// newer intact one counts. Numbers are little endian on every machine
// Moviestracker runs on.

const (
	headerSize, elementSize, metaSize = 16, 16, 64

	branchPage, leafPage = 0x01, 0x02
	bucketElement        = 0x01
	boltMagic            = 0xED0CDAED
	boltVersion          = 2
)

var errDamaged = errors.New("the database is damaged")

// pages is a bbolt database read page by page.
type pages struct {
	file     io.ReaderAt
	size     int64
	pageSize int64
	root     uint64
}

// openPages finds the latest intact state of the database in file.
func openPages(file io.ReaderAt, size int64) (*pages, error) {
	p := &pages{file: file, size: size}
	var latest uint64
	meta := func(at int64) {
		b := make([]byte, headerSize+metaSize)
		if _, err := file.ReadAt(b, at); err != nil {
			return
		}
		b = b[headerSize:]
		sum := fnv.New64a()
		_, _ = sum.Write(b[:56])
		if u32(b) != boltMagic || u32(b[4:]) != boltVersion || u64(b[56:]) != sum.Sum64() {
			return
		}
		pageSize, txid := int64(u32(b[8:])), u64(b[48:])
		if pageSize < headerSize+metaSize || (p.pageSize != 0 && txid < latest) {
			return
		}
		p.pageSize, p.root, latest = pageSize, u64(b[16:]), txid
	}
	meta(0)
	if p.pageSize != 0 {
		meta(p.pageSize)
	} else {
		for at := int64(1024); at <= 64<<10; at *= 2 {
			meta(at)
		}
	}
	if p.pageSize == 0 {
		return nil, errDamaged
	}
	return p, nil
}

// each calls visit with the keys and values of the bucket name, or only with
// the key only when it is not nil. A database without the bucket has none.
func (p *pages) each(name, only []byte, visit func(k, v []byte) error) error {
	var bucket []byte
	err := p.walk(p.root, name, map[uint64]bool{}, func(flags uint32, _, v []byte) error {
		if flags&bucketElement != 0 {
			bucket = v
		}
		return nil
	})
	if err != nil || bucket == nil {
		return err
	}
	if len(bucket) < headerSize { // its root page and sequence
		return errDamaged
	}
	values := func(flags uint32, k, v []byte) error {
		if flags&bucketElement != 0 {
			return nil
		}
		return visit(k, v)
	}
	if root := u64(bucket); root != 0 {
		return p.walk(root, only, map[uint64]bool{}, values)
	}
	// A small bucket is kept as a page inside its value.
	inline := bucket[headerSize:]
	if len(inline) < headerSize || u16(inline[8:]) != leafPage {
		return errDamaged
	}
	return leaves(inline, only, values)
}

// walk visits the elements under the page id. seen stops a damaged database
// that points back at itself.
func (p *pages) walk(id uint64, only []byte, seen map[uint64]bool, visit func(flags uint32, k, v []byte) error) error {
	if seen[id] {
		return errDamaged
	}
	seen[id] = true
	page, err := p.page(id)
	if err != nil {
		return err
	}
	switch u16(page[8:]) {
	case leafPage:
		return leaves(page, only, visit)
	case branchPage:
	default:
		return errDamaged
	}
	count := int(u16(page[10:]))
	// first is the first key under child i.
	first := func(i int) (key []byte, child uint64, err error) {
		e, err := element(page, i)
		if err != nil {
			return nil, 0, err
		}
		key, err = part(e, uint64(u32(e)), uint64(u32(e[4:])))
		return key, u64(e[8:]), err
	}
	for i := range count {
		key, child, err := first(i)
		if err != nil {
			return err
		}
		if only != nil {
			if i > 0 && bytes.Compare(key, only) > 0 {
				return nil
			}
			if i+1 < count {
				next, _, err := first(i + 1)
				if err != nil {
					return err
				}
				if bytes.Compare(next, only) <= 0 {
					continue
				}
			}
		}
		if err := p.walk(child, only, seen, visit); err != nil {
			return err
		}
	}
	return nil
}

// page reads the page id with the pages it continues on.
func (p *pages) page(id uint64) ([]byte, error) {
	n := int64(id) // #nosec G115 -- a number too large turns negative, and is refused
	if n < 0 || n >= p.size/p.pageSize {
		return nil, errDamaged
	}
	at := n * p.pageSize
	header := make([]byte, headerSize)
	if _, err := p.file.ReadAt(header, at); err != nil {
		return nil, err
	}
	length := (int64(u32(header[12:])) + 1) * p.pageSize
	if u64(header) != id || length > p.size-at {
		return nil, errDamaged
	}
	page := make([]byte, length)
	_, err := p.file.ReadAt(page, at)
	if errors.Is(err, io.EOF) {
		err = nil // the whole page was read, up to the end of the file
	}
	return page, err
}

// leaves visits the elements of a leaf page.
func leaves(page, only []byte, visit func(flags uint32, k, v []byte) error) error {
	for i := range int(u16(page[10:])) {
		e, err := element(page, i)
		if err != nil {
			return err
		}
		at, keyLen := uint64(u32(e[4:])), uint64(u32(e[8:]))
		k, err := part(e, at, keyLen)
		if err != nil {
			return err
		}
		if only != nil && !bytes.Equal(k, only) {
			continue
		}
		v, err := part(e, at+keyLen, uint64(u32(e[12:])))
		if err != nil {
			return err
		}
		if err := visit(u32(e), k, v); err != nil {
			return err
		}
	}
	return nil
}

// element is the page from its element i on.
func element(page []byte, i int) ([]byte, error) {
	at := headerSize + i*elementSize
	if at+elementSize > len(page) {
		return nil, errDamaged
	}
	return page[at:], nil
}

// part is n bytes of b from at on.
func part(b []byte, at, n uint64) ([]byte, error) {
	if at+n > uint64(len(b)) { // both came from 32 bits: no overflow
		return nil, errDamaged
	}
	return b[at : at+n], nil
}

func u16(b []byte) uint16 { return binary.LittleEndian.Uint16(b) }
func u32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }
func u64(b []byte) uint64 { return binary.LittleEndian.Uint64(b) }
