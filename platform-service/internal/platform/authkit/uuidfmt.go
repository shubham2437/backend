package authkit

import (
	"encoding/hex"
	"errors"
)

// FormatUUID renders 16 raw bytes as the standard 8-4-4-4-12 hex string.
// Small enough to hand-roll rather than pull in google/uuid for this one
// conversion — pgtype.UUID already gives us the byte array everywhere else.
func FormatUUID(b [16]byte) string {
	buf := make([]byte, 36)
	hex.Encode(buf[0:8], b[0:4])
	buf[8] = '-'
	hex.Encode(buf[9:13], b[4:6])
	buf[13] = '-'
	hex.Encode(buf[14:18], b[6:8])
	buf[18] = '-'
	hex.Encode(buf[19:23], b[8:10])
	buf[23] = '-'
	hex.Encode(buf[24:36], b[10:16])
	return string(buf)
}

// ParseUUID is FormatUUID's inverse — used to turn a JWT's "uid" claim back
// into the 16 bytes pgtype.UUID wants.
func ParseUUID(s string) ([16]byte, error) {
	var b [16]byte
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return b, errors.New("authn: malformed uuid")
	}
	hexStr := s[0:8] + s[9:13] + s[14:18] + s[19:23] + s[24:36]
	decoded, err := hex.DecodeString(hexStr)
	if err != nil || len(decoded) != 16 {
		return b, errors.New("authn: malformed uuid")
	}
	copy(b[:], decoded)
	return b, nil
}
