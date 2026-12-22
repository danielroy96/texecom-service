// Package wintex reads and writes Wintex's account files: the .tdf (a header, the panel's config
// memory image and Wintex's own text records; a factory-default .def is the same without records)
// and the .cif (the account card). The layouts are in docs/wintex-files.md, read from Wintex.exe
// 8.2.1.15.
package wintex

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// HeaderSize is the .tdf/.def header in front of the image.
const HeaderSize = 0x24

// RecordSize is one of Wintex's text records after the image.
const RecordSize = 0x4C

// recordText is the longest text a record holds (a short string[64]).
const recordText = 64

// Record is one of Wintex's own labels after the image. They stay in Wintex (they aren't
// panel settings); a round trip keeps them as they were.
type Record struct {
	Type  uint32
	Index uint32
	Text  string
	raw   [RecordSize]byte
}

// TDF is a .tdf (or .def): the config memory image, with the account's key.
type TDF struct {
	Key          uint16 // the .cif's text key; 0 in the .def files
	FilePassword string // CIF.FilePassword again, not the UDL password (that's in the image and the .cif)
	Image        []byte // config memory from panel address 0
	Records      []Record
	header       [HeaderSize]byte // as read: Wintex doesn't clear its unused bytes (0x02, 0x1F)
}

// ErrNotTDF is a file that isn't a .tdf or .def Wintex would accept.
var ErrNotTDF = errors.New("not a Wintex .tdf or .def file")

// ReadTDF parses a .tdf or .def, checking its header as Wintex does (0x55ABE4): the sizes must
// agree with the file and the check must bring the header's sum to a multiple of 10,000.
func ReadTDF(b []byte) (*TDF, error) {
	if len(b) < HeaderSize {
		return nil, fmt.Errorf("%w: %d bytes", ErrNotTDF, len(b))
	}
	key := binary.LittleEndian.Uint16(b[0:])
	img := binary.LittleEndian.Uint32(b[4:])
	total := binary.LittleEndian.Uint32(b[8:])
	n := binary.LittleEndian.Uint16(b[0x0C:])
	if checksum(b[:HeaderSize])%10000 != 0 {
		return nil, fmt.Errorf("%w: header check fails", ErrNotTDF)
	}
	if int(total) != len(b) || int(img)+HeaderSize+int(n)*RecordSize != len(b) {
		return nil, fmt.Errorf("%w: sizes (image %d, file %d, %d records) don't match %d bytes", ErrNotTDF, img, total, n, len(b))
	}
	t := &TDF{Key: key, FilePassword: decode(shortString(b[0x0E:0x1F]), key)}
	copy(t.header[:], b)
	t.Image = append([]byte(nil), b[HeaderSize:HeaderSize+int(img)]...)
	for i := range int(n) {
		r := b[HeaderSize+int(img)+i*RecordSize:][:RecordSize]
		rec := Record{Type: binary.LittleEndian.Uint32(r[0:]), Index: binary.LittleEndian.Uint32(r[4:]), Text: shortString(r[8:])}
		copy(rec.raw[:], r)
		t.Records = append(t.Records, rec)
	}
	return t, nil
}

// Bytes writes the .tdf as Wintex does (0x55BA70).
func (t *TDF) Bytes() []byte {
	n := len(t.Records)
	b := make([]byte, HeaderSize+len(t.Image)+n*RecordSize)
	copy(b, t.header[:])
	binary.LittleEndian.PutUint16(b[0:], t.Key)
	binary.LittleEndian.PutUint32(b[4:], uint32(len(t.Image)))
	binary.LittleEndian.PutUint32(b[8:], uint32(len(b)))
	binary.LittleEndian.PutUint16(b[0x0C:], uint16(n))
	putShortString(b[0x0E:0x1F], encode(t.FilePassword, t.Key))
	binary.LittleEndian.PutUint32(b[0x20:], 0)
	binary.LittleEndian.PutUint32(b[0x20:], 10000-checksum(b[:HeaderSize])%10000)
	copy(b[HeaderSize:], t.Image)
	for i, rec := range t.Records {
		r := b[HeaderSize+len(t.Image)+i*RecordSize:][:RecordSize]
		copy(r, rec.raw[:])
		binary.LittleEndian.PutUint32(r[0:], rec.Type)
		binary.LittleEndian.PutUint32(r[4:], rec.Index)
		if rec.Text != shortString(r[8:]) {
			clear(r[8:])
			putShortString(r[8:8+1+recordText], rec.Text)
		}
	}
	return b
}

// checksum is Wintex's header sum: key, image size, file size, record count, the check word, and
// the 16 bytes from 0x0E.
func checksum(h []byte) uint32 {
	s := uint32(binary.LittleEndian.Uint16(h[0:])) + binary.LittleEndian.Uint32(h[4:]) + binary.LittleEndian.Uint32(h[8:]) +
		uint32(binary.LittleEndian.Uint16(h[0x0C:])) + binary.LittleEndian.Uint32(h[0x20:])
	for _, c := range h[0x0E:0x1E] {
		s += uint32(c)
	}
	return s
}

// shortString reads a Delphi short string: a length byte, then the characters.
func shortString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	n := min(int(b[0]), len(b)-1)
	return string(b[1 : 1+n])
}

// putShortString writes s as a short string filling b (s cut to fit).
func putShortString(b []byte, s string) {
	clear(b)
	n := min(len(s), len(b)-1, 255)
	b[0] = byte(n)
	copy(b[1:], s[:n])
}

// encode and decode are Wintex's text key (0x524F00, 0x524FA0): each character plus or minus the key.
func encode(s string, key uint16) string { return shift(s, int(key)) }
func decode(s string, key uint16) string { return shift(s, -int(key)) }

func shift(s string, by int) string {
	b := []byte(s)
	for i := range b {
		b[i] = byte(int(b[i]) + by)
	}
	return string(b)
}
