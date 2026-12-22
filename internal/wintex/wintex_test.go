package wintex

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"testing"
)

// A .def header as Wintex ships it (PE64_V6_ENG.def): key 0, a 32 KB image, Wintex's own file
// password as hex text, and the check 3580 that brings the sum to 70,000.
var defHeader = []byte{
	0x00, 0x00, 0x00, 0x00, 0x00, 0x80, 0x00, 0x00, 0x24, 0x80, 0x00, 0x00, 0x00, 0x00, 0x10, '5',
	'4', '6', '5', '7', '8', '6', '5', '6', '3', '6', 'F', '6', 'D', '3', '1', 0x00,
	0xFC, 0x0D, 0x00, 0x00,
}

func TestReadsADefHeader(t *testing.T) {
	b := append(append([]byte(nil), defHeader...), make([]byte, 0x8000)...)
	b[HeaderSize+0x1100] = 'C'
	d, err := ReadTDF(b)
	if err != nil {
		t.Fatal(err)
	}
	if d.Key != 0 || d.FilePassword != "54657865636F6D31" || len(d.Image) != 0x8000 || d.Image[0x1100] != 'C' || len(d.Records) != 0 {
		t.Fatalf("read %+v", d)
	}
	// Written back, it's the same file, check included.
	if got := d.Bytes(); !bytes.Equal(got, b) {
		t.Fatalf("header written back as % x, want % x", got[:HeaderSize], b[:HeaderSize])
	}
}

func TestRoundTripsATDF(t *testing.T) {
	img := make([]byte, 0x8000)
	for i := range img {
		img[i] = byte(i * 7)
	}
	in := &TDF{Key: 0x1234, FilePassword: "1234", Image: img, Records: []Record{
		{Type: 1, Index: 3, Text: "Front door"}, {Type: 8, Index: 99, Text: "A label sixty-four characters long, which is what a record holds."[:64]},
	}}
	b := in.Bytes()
	if len(b) != HeaderSize+0x8000+2*RecordSize {
		t.Fatalf("%d bytes", len(b))
	}
	if checksum(b[:HeaderSize])%10000 != 0 {
		t.Fatal("check doesn't balance")
	}
	// The password is stored shifted by the key's low byte (0x34): '1' + 0x34 = 'e'.
	if b[0x0E] != 4 || b[0x0F] != '1'+0x34 {
		t.Fatalf("password stored as % x", b[0x0E:0x13])
	}
	out, err := ReadTDF(b)
	if err != nil {
		t.Fatal(err)
	}
	if out.Key != in.Key || out.FilePassword != in.FilePassword || !bytes.Equal(out.Image, img) || len(out.Records) != 2 ||
		out.Records[0].Text != "Front door" || out.Records[1].Index != 99 || out.Records[1].Text != in.Records[1].Text {
		t.Fatalf("read back %+v", out.Records)
	}
	if !bytes.Equal(out.Bytes(), b) {
		t.Fatal("not byte for byte the same written again")
	}
}

func TestRefusesBadFiles(t *testing.T) {
	good := (&TDF{Image: make([]byte, 0x100)}).Bytes()
	for name, b := range map[string][]byte{
		"short":     good[:10],
		"truncated": good[:len(good)-1],
		"bad check": func() []byte { c := bytes.Clone(good); c[0x20]++; return c }(),
		"wrong size": func() []byte {
			c := bytes.Clone(good)
			binary.LittleEndian.PutUint32(c[8:], uint32(len(c)+1))
			binary.LittleEndian.PutUint32(c[0x20:], 0)
			binary.LittleEndian.PutUint32(c[0x20:], 10000-checksum(c[:HeaderSize])%10000)
			return c
		}(),
	} {
		if _, err := ReadTDF(b); !errors.Is(err, ErrNotTDF) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRoundTripsACIF(t *testing.T) {
	c := &CIF{Key: 7, Ref: "HOME", Name: "Alex", Address: [4]string{"1 The Street", "Town"}, Postcode: "AB1 2CD",
		Telephone: "01234 567890", PanelType: 0x13, Version: "6.06", UDLPassword: "udl123", FilePassword: "1234"}
	b := c.Bytes()
	if len(b) != CIFSize || binary.LittleEndian.Uint16(b) != 7 || b[0x150] != 0x13 {
		t.Fatalf("% x", b[:4])
	}
	// The reference is plain (it's the file name); the rest is shifted by the key.
	if string(b[3:7]) != "HOME" || b[0x1C] != 4 || b[0x1D] != 'A'+7 {
		t.Fatalf("ref % x, name % x", b[2:8], b[0x1C:0x20])
	}
	got, err := ReadCIF(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Ref != "HOME" || got.Name != "Alex" || got.Address[1] != "Town" || got.Postcode != "AB1 2CD" ||
		got.Version != "6.06" || got.FilePassword != "1234" || got.UDLPassword != "udl123" || b[0x15D] != 6 || b[0x15E] != 'u'+7 || got.PanelType != 0x13 {
		t.Fatalf("read back %+v", got)
	}
	if !bytes.Equal(got.Bytes(), b) {
		t.Fatal("not byte for byte the same written again")
	}
	if m, ok := ModelOf(got.PanelType); !ok || m != "Elite 64" {
		t.Fatal(m)
	}
}

// TestReadsWintexDefaults reads a real .def when WINTEX_DEF names one (they aren't kept in the
// repo): it must parse and write back byte for byte.
func TestReadsWintexDefaults(t *testing.T) {
	path := os.Getenv("WINTEX_DEF")
	if path == "" {
		t.Skip("WINTEX_DEF not set")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	d, err := ReadTDF(b)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(d.Bytes(), b) {
		t.Fatal("written back differently")
	}
}
