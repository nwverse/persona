// Package qrtext encodes QR matrices as plain rows of '0' and '1' characters without quiet zones.
//
//persona:layer library
package qrtext

import (
	"strings"

	"rsc.io/qr"
)

// Rows encodes text at QR error-correction level L and returns one '0'/'1' string per row plus the matrix side length.
func Rows(text string) ([]string, int, error) {
	code, err := qr.Encode(text, qr.L)
	if err != nil {
		return nil, 0, err
	}
	rows := make([]string, code.Size)
	var b strings.Builder
	for y := range code.Size {
		b.Reset()
		b.Grow(code.Size)
		for x := range code.Size {
			if code.Black(x, y) {
				b.WriteByte('1')
			} else {
				b.WriteByte('0')
			}
		}
		rows[y] = b.String()
	}
	return rows, code.Size, nil
}
