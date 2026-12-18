// ed25519.go — Ed25519 signature verification (RFC 8032) for agent requests.
//
// Leither offers no verification routine, and the interpreter registers neither
// crypto/ed25519 nor crypto/sha512, so both are written here on top of math/big,
// which it does register. Speed is not a concern: one check per signed post.
// Like the rest of the app, nothing is initialised at package level, which the
// interpreter does not run.
package lapp

import "math/big"

// ed25519VerifyBase64 checks a detached signature over message. The public key
// and the signature are base64, as the agents send and store them.
func ed25519VerifyBase64(publicKey, message, signature string) (bool, error) {
	pub, err := base64Decode(publicKey)
	if err != nil {
		return false, err
	}
	sig, err := base64Decode(signature)
	if err != nil {
		return false, err
	}
	return ed25519Verify(pub, []byte(message), sig), nil
}

// ed25519Verify follows RFC 8032 section 5.1.7, as Go's crypto/ed25519 does:
// S must be below the group order, and [S]B - [k]A must encode to R exactly.
func ed25519Verify(pub, msg, sig []byte) bool {
	if len(pub) != 32 || len(sig) != 64 {
		return false
	}
	c := newEdCurve()
	s := leInt(sig[32:])
	if s.Cmp(c.l) >= 0 {
		return false
	}
	a, ok := c.decode(pub)
	if !ok {
		return false
	}
	k := leInt(sha512Sum(append(append(append([]byte{}, sig[:32]...), pub...), msg...)))
	k.Mod(k, c.l)
	r := c.add(c.mul(s, c.base()), c.mul(k, c.neg(a)))
	got := c.encode(r)
	for i := range got {
		if got[i] != sig[i] {
			return false
		}
	}
	return true
}

// edCurve holds the constants of edwards25519.
type edCurve struct {
	p, d, l, sqrtM1 *big.Int
}

// edPoint is a point in extended coordinates: x = X/Z, y = Y/Z, xy = T/Z.
type edPoint struct {
	x, y, z, t *big.Int
}

func newEdCurve() *edCurve {
	one := big.NewInt(1)
	p := new(big.Int).Sub(new(big.Int).Lsh(one, 255), big.NewInt(19))
	c := &edCurve{p: p}
	// d = -121665/121666
	c.d = c.mulMod(big.NewInt(-121665), new(big.Int).ModInverse(big.NewInt(121666), p))
	// l = 2^252 + 27742317777372353535851937790883648493
	tail, _ := new(big.Int).SetString("27742317777372353535851937790883648493", 10)
	c.l = new(big.Int).Add(new(big.Int).Lsh(one, 252), tail)
	// sqrt(-1) = 2^((p-1)/4)
	c.sqrtM1 = new(big.Int).Exp(big.NewInt(2), new(big.Int).Rsh(new(big.Int).Sub(p, one), 2), p)
	return c
}

func (c *edCurve) mulMod(a, b *big.Int) *big.Int {
	r := new(big.Int).Mul(a, b)
	return r.Mod(r, c.p)
}

func (c *edCurve) addMod(a, b *big.Int) *big.Int {
	r := new(big.Int).Add(a, b)
	return r.Mod(r, c.p)
}

func (c *edCurve) subMod(a, b *big.Int) *big.Int {
	r := new(big.Int).Sub(a, b)
	return r.Mod(r, c.p)
}

// base is the generator B, whose y is 4/5 and whose x is even.
func (c *edCurve) base() edPoint {
	y := c.mulMod(big.NewInt(4), new(big.Int).ModInverse(big.NewInt(5), c.p))
	b, _ := c.decode(leBytes(y))
	return b
}

func (c *edCurve) identity() edPoint {
	return edPoint{big.NewInt(0), big.NewInt(1), big.NewInt(1), big.NewInt(0)}
}

// add is the unified addition of RFC 8032 section 5.1.4; it also doubles.
func (c *edCurve) add(p, q edPoint) edPoint {
	a := c.mulMod(c.subMod(p.y, p.x), c.subMod(q.y, q.x))
	b := c.mulMod(c.addMod(p.y, p.x), c.addMod(q.y, q.x))
	cc := c.mulMod(c.mulMod(c.mulMod(p.t, big.NewInt(2)), c.d), q.t)
	d := c.mulMod(c.mulMod(p.z, big.NewInt(2)), q.z)
	e, f, g, h := c.subMod(b, a), c.subMod(d, cc), c.addMod(d, cc), c.addMod(b, a)
	return edPoint{c.mulMod(e, f), c.mulMod(g, h), c.mulMod(f, g), c.mulMod(e, h)}
}

func (c *edCurve) neg(p edPoint) edPoint {
	return edPoint{c.subMod(big.NewInt(0), p.x), p.y, p.z, c.subMod(big.NewInt(0), p.t)}
}

func (c *edCurve) mul(k *big.Int, p edPoint) edPoint {
	r := c.identity()
	for i := k.BitLen() - 1; i >= 0; i-- {
		r = c.add(r, r)
		if k.Bit(i) == 1 {
			r = c.add(r, p)
		}
	}
	return r
}

// decode recovers a point from its 32-byte encoding (RFC 8032 section 5.1.3).
func (c *edCurve) decode(b []byte) (edPoint, bool) {
	if len(b) != 32 {
		return edPoint{}, false
	}
	y := leInt(b)
	sign := y.Bit(255)
	y.SetBit(y, 255, 0)
	if y.Cmp(c.p) >= 0 {
		return edPoint{}, false
	}
	one := big.NewInt(1)
	yy := c.mulMod(y, y)
	den := c.addMod(c.mulMod(c.d, yy), one)
	xx := c.mulMod(c.subMod(yy, one), new(big.Int).ModInverse(den, c.p))
	// x = xx^((p+3)/8), corrected by sqrt(-1) when that squares to -xx.
	x := new(big.Int).Exp(xx, new(big.Int).Rsh(new(big.Int).Add(c.p, big.NewInt(3)), 3), c.p)
	if c.mulMod(x, x).Cmp(xx) != 0 {
		x = c.mulMod(x, c.sqrtM1)
	}
	if c.mulMod(x, x).Cmp(xx) != 0 {
		return edPoint{}, false
	}
	if x.Sign() == 0 && sign == 1 {
		return edPoint{}, false
	}
	if x.Bit(0) != sign {
		x = c.subMod(big.NewInt(0), x)
	}
	return edPoint{x, y, big.NewInt(1), c.mulMod(x, y)}, true
}

func (c *edCurve) encode(p edPoint) []byte {
	zi := new(big.Int).ModInverse(p.z, c.p)
	x, y := c.mulMod(p.x, zi), c.mulMod(p.y, zi)
	if x.Bit(0) == 1 {
		y.SetBit(y, 255, 1)
	}
	return leBytes(y)
}

// leInt reads a little-endian unsigned integer.
func leInt(b []byte) *big.Int {
	be := make([]byte, len(b))
	for i := range b {
		be[len(b)-1-i] = b[i]
	}
	return new(big.Int).SetBytes(be)
}

// leBytes writes a value below 2^256 as 32 little-endian bytes.
func leBytes(n *big.Int) []byte {
	be := n.Bytes()
	out := make([]byte, 32)
	for i := range be {
		out[i] = be[len(be)-1-i]
	}
	return out
}

// sha512Sum is SHA-512 (FIPS 180-4), written out for the same reason as
// sha256Sum in content_id.go.
func sha512Sum(msg []byte) []byte {
	k := []uint64{
		0x428a2f98d728ae22, 0x7137449123ef65cd, 0xb5c0fbcfec4d3b2f, 0xe9b5dba58189dbbc,
		0x3956c25bf348b538, 0x59f111f1b605d019, 0x923f82a4af194f9b, 0xab1c5ed5da6d8118,
		0xd807aa98a3030242, 0x12835b0145706fbe, 0x243185be4ee4b28c, 0x550c7dc3d5ffb4e2,
		0x72be5d74f27b896f, 0x80deb1fe3b1696b1, 0x9bdc06a725c71235, 0xc19bf174cf692694,
		0xe49b69c19ef14ad2, 0xefbe4786384f25e3, 0x0fc19dc68b8cd5b5, 0x240ca1cc77ac9c65,
		0x2de92c6f592b0275, 0x4a7484aa6ea6e483, 0x5cb0a9dcbd41fbd4, 0x76f988da831153b5,
		0x983e5152ee66dfab, 0xa831c66d2db43210, 0xb00327c898fb213f, 0xbf597fc7beef0ee4,
		0xc6e00bf33da88fc2, 0xd5a79147930aa725, 0x06ca6351e003826f, 0x142929670a0e6e70,
		0x27b70a8546d22ffc, 0x2e1b21385c26c926, 0x4d2c6dfc5ac42aed, 0x53380d139d95b3df,
		0x650a73548baf63de, 0x766a0abb3c77b2a8, 0x81c2c92e47edaee6, 0x92722c851482353b,
		0xa2bfe8a14cf10364, 0xa81a664bbc423001, 0xc24b8b70d0f89791, 0xc76c51a30654be30,
		0xd192e819d6ef5218, 0xd69906245565a910, 0xf40e35855771202a, 0x106aa07032bbd1b8,
		0x19a4c116b8d2d0c8, 0x1e376c085141ab53, 0x2748774cdf8eeb99, 0x34b0bcb5e19b48a8,
		0x391c0cb3c5c95a63, 0x4ed8aa4ae3418acb, 0x5b9cca4f7763e373, 0x682e6ff3d6b2b8a3,
		0x748f82ee5defb2fc, 0x78a5636f43172f60, 0x84c87814a1f0ab72, 0x8cc702081a6439ec,
		0x90befffa23631e28, 0xa4506cebde82bde9, 0xbef9a3f7b2c67915, 0xc67178f2e372532b,
		0xca273eceea26619c, 0xd186b8c721c0c207, 0xeada7dd6cde0eb1e, 0xf57d4f7fee6ed178,
		0x06f067aa72176fba, 0x0a637dc5a2c898a6, 0x113f9804bef90dae, 0x1b710b35131c471b,
		0x28db77f523047d84, 0x32caab7b40c72493, 0x3c9ebe0a15c9bebc, 0x431d67c49c100d4c,
		0x4cc5d4becb3e42b6, 0x597f299cfc657e2a, 0x5fcb6fab3ad6faec, 0x6c44198c4a475817,
	}
	h := []uint64{
		0x6a09e667f3bcc908, 0xbb67ae8584caa73b, 0x3c6ef372fe94f82b, 0xa54ff53a5f1d36f1,
		0x510e527fade682d1, 0x9b05688c2b3e6c1f, 0x1f83d9abfb41bd6b, 0x5be0cd19137e2179,
	}
	rotr := func(x uint64, n uint) uint64 { return x>>n | x<<(64-n) }

	size := uint64(len(msg)) * 8
	data := append(append([]byte{}, msg...), 0x80)
	for len(data)%128 != 112 {
		data = append(data, 0)
	}
	// The length field is 128 bits; messages here never need the upper half.
	data = append(data, 0, 0, 0, 0, 0, 0, 0, 0)
	for i := 7; i >= 0; i-- {
		data = append(data, byte(size>>uint(8*i)))
	}

	w := make([]uint64, 80)
	for p := 0; p < len(data); p += 128 {
		for i := 0; i < 16; i++ {
			var x uint64
			for j := 0; j < 8; j++ {
				x = x<<8 | uint64(data[p+8*i+j])
			}
			w[i] = x
		}
		for i := 16; i < 80; i++ {
			s0 := rotr(w[i-15], 1) ^ rotr(w[i-15], 8) ^ w[i-15]>>7
			s1 := rotr(w[i-2], 19) ^ rotr(w[i-2], 61) ^ w[i-2]>>6
			w[i] = w[i-16] + s0 + w[i-7] + s1
		}
		v := append([]uint64{}, h...)
		for i := 0; i < 80; i++ {
			s1 := rotr(v[4], 14) ^ rotr(v[4], 18) ^ rotr(v[4], 41)
			t1 := v[7] + s1 + (v[4]&v[5] ^ ^v[4]&v[6]) + k[i] + w[i]
			s0 := rotr(v[0], 28) ^ rotr(v[0], 34) ^ rotr(v[0], 39)
			t2 := s0 + (v[0]&v[1] ^ v[0]&v[2] ^ v[1]&v[2])
			v[7], v[6], v[5], v[4], v[3], v[2], v[1], v[0] = v[6], v[5], v[4], v[3]+t1, v[2], v[1], v[0], t1+t2
		}
		for i := range h {
			h[i] += v[i]
		}
	}
	out := make([]byte, 0, 64)
	for _, x := range h {
		for i := 7; i >= 0; i-- {
			out = append(out, byte(x>>uint(8*i)))
		}
	}
	return out
}
