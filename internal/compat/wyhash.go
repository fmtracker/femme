package compat

import (
	"encoding/binary"
	"math/bits"
)

const (
	k0 = 0xa0761d6478bd642f
	k1 = 0xe7037ed1a0b428db
	k2 = 0x8ebc6af09c88c6e3
	k3 = 0x589965cc75374cc3
)

func r4(b []byte) uint64 { return uint64(binary.LittleEndian.Uint32(b)) }
func r8(b []byte) uint64 { return binary.LittleEndian.Uint64(b) }

func mix(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	return hi ^ lo
}

// Hash is Wyhash as Zig has it, which names the bodies clients have cached.
func Hash(seed uint64, in []byte) uint64 {
	n := len(in)
	s0 := seed ^ mix(seed^k0, k1)
	s1, s2 := s0, s0
	var a, b uint64
	switch {
	case n > 16:
		i := 0
		if n >= 48 {
			for ; i+48 < n; i += 48 {
				p := in[i:]
				s0 = mix(r8(p)^k1, r8(p[8:])^s0)
				s1 = mix(r8(p[16:])^k2, r8(p[24:])^s1)
				s2 = mix(r8(p[32:])^k3, r8(p[40:])^s2)
			}
			s0 ^= s1 ^ s2
		}
		for t := in[i:]; len(t) > 16; t = t[16:] {
			s0 = mix(r8(t)^k1, r8(t[8:])^s0)
		}
		a, b = r8(in[n-16:]), r8(in[n-8:])
	case n >= 4:
		end, q := n-4, (n>>3)<<2
		a = r4(in)<<32 | r4(in[q:])
		b = r4(in[end:])<<32 | r4(in[end-q:])
	case n > 0:
		a = uint64(in[0])<<16 | uint64(in[n>>1])<<8 | uint64(in[n-1])
	}
	hi, lo := bits.Mul64(a^k1, b^s0)
	return mix(lo^k0^uint64(n), hi^k1)
}
