// Package ulid generates lexicographically sortable unique IDs (ULID format).
package ulid

import (
	"crypto/rand"
	"sync"
	"time"
)

const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var (
	mu       sync.Mutex
	lastMS   uint64
	lastRand [10]byte
)

// New returns a new ULID string. IDs created in the same millisecond are
// strictly increasing.
func New() string {
	mu.Lock()
	defer mu.Unlock()
	ms := uint64(time.Now().UnixMilli())
	var r [10]byte
	if ms == lastMS {
		r = lastRand
		for i := 9; i >= 0; i-- {
			r[i]++
			if r[i] != 0 {
				break
			}
		}
	} else {
		rand.Read(r[:]) // never fails since Go 1.24
	}
	lastMS, lastRand = ms, r

	var b [16]byte
	b[0], b[1], b[2], b[3], b[4], b[5] = byte(ms>>40), byte(ms>>32), byte(ms>>24), byte(ms>>16), byte(ms>>8), byte(ms) //nolint:gosec // G115: intentional truncation to the byte that is being extracted
	copy(b[6:], r[:])
	return encode(b)
}

func encode(b [16]byte) string {
	var out [26]byte
	// 128 bits -> 26 base32 chars; the first char carries the top 3 bits.
	var acc uint64
	bits := 2 // pad to 130 bits
	idx := 0
	for _, v := range b {
		acc = acc<<8 | uint64(v)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out[idx] = alphabet[(acc>>uint(bits))&31]
			idx++
		}
	}
	return string(out[:])
}
