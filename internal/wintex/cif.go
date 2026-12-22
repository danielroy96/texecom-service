package wintex

import (
	"encoding/binary"
	"fmt"
)

// CIFSize is the .cif's one record.
const CIFSize = 0x230

// Wintex's panel type codes (the .cif's byte at 0x150; the switch in Wintex's 0x537F5C).
var panelTypes = map[string]byte{
	"Elite 12": 0x12, "Elite 24": 0x0D, "Elite 48": 0x0E, "Elite 88": 0x0F, "Elite 168": 0x10, "Elite 640": 0x11, "Elite 64": 0x13,
}

// PanelType is Wintex's code for a model, as this service names it ("Elite 64").
func PanelType(model string) (byte, bool) {
	c, ok := panelTypes[model]
	return c, ok
}

// ModelOf is the model for one of Wintex's panel type codes.
func ModelOf(code byte) (string, bool) {
	for m, c := range panelTypes {
		if c == code {
			return m, true
		}
	}
	return "", false
}

// A text field of the .cif: its offset and the short string's size. Ref isn't encrypted.
type cifField struct {
	off, size int
}

var (
	cifRef      = cifField{0x002, 25}
	cifName     = cifField{0x01C, 50}
	cifAddress  = [4]cifField{{0x04F, 50}, {0x082, 50}, {0x0B5, 50}, {0x0E8, 50}}
	cifPostcode = cifField{0x11B, 8}
	cifTel      = cifField{0x124, 15}
	cifFax      = cifField{0x134, 15}
	cifVersion  = cifField{0x152, 8}
	cifUDL      = cifField{0x15D, 16} // the account form's "UDL password" box (Wintex 0x620391)
	cifFilePass = cifField{0x1D8, 16}
)

const cifPanelType = 0x150

// CIF is a Wintex account card. Fields not named here are kept as they were read.
type CIF struct {
	Key       uint16
	Ref       string // account reference, also the files' name
	Name      string
	Address   [4]string
	Postcode  string
	Telephone string
	Fax       string
	PanelType byte   // Wintex's model code (PanelType)
	Version   string // software version, "6.06" say
	// UDLPassword is what Wintex logs in to the panel with.
	UDLPassword string
	// FilePassword isn't the panel's: it's the password of the Wintex installation that made the
	// file, which another refuses to open it without (0x559780). With key 0 it isn't checked.
	FilePassword string
	raw          [CIFSize]byte
}

// ReadCIF parses a .cif.
func ReadCIF(b []byte) (*CIF, error) {
	if len(b) != CIFSize {
		return nil, fmt.Errorf("not a Wintex .cif: %d bytes, want %d", len(b), CIFSize)
	}
	c := &CIF{Key: binary.LittleEndian.Uint16(b)}
	copy(c.raw[:], b)
	get := func(f cifField) string { return decode(shortString(b[f.off:f.off+1+f.size]), c.Key) }
	c.Ref = shortString(b[cifRef.off : cifRef.off+1+cifRef.size])
	c.Name = get(cifName)
	for i, f := range cifAddress {
		c.Address[i] = get(f)
	}
	c.Postcode, c.Telephone, c.Fax = get(cifPostcode), get(cifTel), get(cifFax)
	c.PanelType = b[cifPanelType]
	c.Version, c.UDLPassword, c.FilePassword = get(cifVersion), get(cifUDL), get(cifFilePass)
	return c, nil
}

// Bytes writes the .cif as Wintex does (0x559098).
func (c *CIF) Bytes() []byte {
	b := c.raw
	binary.LittleEndian.PutUint16(b[:], c.Key)
	put := func(f cifField, s string) { putShortString(b[f.off:f.off+1+f.size], encode(s, c.Key)) }
	putShortString(b[cifRef.off:cifRef.off+1+cifRef.size], c.Ref)
	put(cifName, c.Name)
	for i, f := range cifAddress {
		put(f, c.Address[i])
	}
	put(cifPostcode, c.Postcode)
	put(cifTel, c.Telephone)
	put(cifFax, c.Fax)
	b[cifPanelType] = c.PanelType
	put(cifVersion, c.Version)
	put(cifUDL, c.UDLPassword)
	put(cifFilePass, c.FilePassword)
	return b[:]
}
