// content_id.go — object ids worked out without asking Leither.
//
// Use this, not MMCreate, for the id of a secret value: a mark is not private.
package lapp

// contentMimeiID is the id MMCreate gives a File object created by author with
// this mark: SHA-256 over the four parts, cut to 160 bits, plus the 2-bit object
// type, in URL-safe base64 with the first and last characters swapped. Peers
// recompute ids to verify them, so Leither cannot change this rule.
func contentMimeiID(author, appID, ext, mark string) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	sum := sha256Sum([]byte(author + "\x06" + appID + "\x06" + ext + "\x06" + mark))
	out := make([]byte, 0, 27)
	var bits uint32
	n := 0
	for _, b := range sum[:20] {
		bits = bits<<8 | uint32(b)
		n += 8
		for n >= 6 {
			n -= 6
			out = append(out, alphabet[bits>>uint(n)&63])
		}
	}
	out = append(out, alphabet[(bits<<2|uint32(mimeiTypeFile))&63])
	out[0], out[26] = out[26], out[0]
	return string(out)
}

// sha256Sum is SHA-256 (FIPS 180-4). The node's interpreter has no crypto
// packages. The constants are the first 32 bits of the fractional parts of the
// cube and square roots of the first primes.
func sha256Sum(msg []byte) []byte {
	k := []uint32{
		0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
		0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
		0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
		0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
		0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
		0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
		0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
		0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
	}
	h := []uint32{0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19}
	rotr := func(x uint32, n uint) uint32 { return x>>n | x<<(32-n) }

	size := uint64(len(msg)) * 8
	data := append(append([]byte{}, msg...), 0x80)
	for len(data)%64 != 56 {
		data = append(data, 0)
	}
	for i := 7; i >= 0; i-- {
		data = append(data, byte(size>>uint(8*i)))
	}

	w := make([]uint32, 64)
	for p := 0; p < len(data); p += 64 {
		for i := 0; i < 16; i++ {
			j := p + 4*i
			w[i] = uint32(data[j])<<24 | uint32(data[j+1])<<16 | uint32(data[j+2])<<8 | uint32(data[j+3])
		}
		for i := 16; i < 64; i++ {
			s0 := rotr(w[i-15], 7) ^ rotr(w[i-15], 18) ^ w[i-15]>>3
			s1 := rotr(w[i-2], 17) ^ rotr(w[i-2], 19) ^ w[i-2]>>10
			w[i] = w[i-16] + s0 + w[i-7] + s1
		}
		v := append([]uint32{}, h...)
		for i := 0; i < 64; i++ {
			s1 := rotr(v[4], 6) ^ rotr(v[4], 11) ^ rotr(v[4], 25)
			t1 := v[7] + s1 + (v[4]&v[5] ^ ^v[4]&v[6]) + k[i] + w[i]
			s0 := rotr(v[0], 2) ^ rotr(v[0], 13) ^ rotr(v[0], 22)
			t2 := s0 + (v[0]&v[1] ^ v[0]&v[2] ^ v[1]&v[2])
			v[7], v[6], v[5], v[4], v[3], v[2], v[1], v[0] = v[6], v[5], v[4], v[3]+t1, v[2], v[1], v[0], t1+t2
		}
		for i := range h {
			h[i] += v[i]
		}
	}
	out := make([]byte, 0, 32)
	for _, x := range h {
		out = append(out, byte(x>>24), byte(x>>16), byte(x>>8), byte(x))
	}
	return out
}
