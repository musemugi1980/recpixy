package pixy

// crypto.c の移植。AES 自体は Go 標準の crypto/aes を使い、
// CTR の回し方と RSA の使い方だけを C の意味に合わせる。

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"math/big"
)

// ctr は crypto.c の aes_ctr の移植。
// 鍵ストリームのブロックは「今の IV を暗号化してから、IV の末尾
// counterBytes バイトをビッグエンディアンで +1 する」順で作る。
// used がブロック途中を指すので、XOR を分割して呼んでも切れ目なく続く。
type ctr struct {
	block        cipher.Block
	iv           [16]byte // 次に暗号化するカウンタ値
	stream       [16]byte // 今の鍵ストリームブロック
	used         int      // stream の消費位置（初期値 16 = 未生成）
	counterBytes int
}

func newCTR(key, iv []byte, counterBytes int) (*ctr, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	c := &ctr{block: b, used: 16, counterBytes: counterBytes}
	copy(c.iv[:], iv)
	return c, nil
}

// IV は次のブロックに使うカウンタ値（C の c->iv の写し）。
func (c *ctr) IV() [16]byte { return c.iv }

func (c *ctr) xor(dst []byte) {
	for i := range dst {
		if c.used == 16 {
			c.block.Encrypt(c.stream[:], c.iv[:])
			// 末尾 counterBytes バイトを末尾から繰り上がりなしまで +1
			for j := 15; j >= 16-c.counterBytes; j-- {
				c.iv[j]++
				if c.iv[j] != 0 {
					break
				}
			}
			c.used = 0
		}
		dst[i] ^= c.stream[c.used]
		c.used++
	}
}

// aesEncryptBlock / aesDecryptBlock は AES-128 の 1 ブロック処理。
func aesEncryptBlock(key, in []byte) ([16]byte, error) {
	var out [16]byte
	b, err := aes.NewCipher(key)
	if err != nil {
		return out, err
	}
	b.Encrypt(out[:], in)
	return out, nil
}

func aesDecryptBlock(key, in []byte) ([16]byte, error) {
	var out [16]byte
	b, err := aes.NewCipher(key)
	if err != nil {
		return out, err
	}
	b.Decrypt(out[:], in)
	return out, nil
}

// --- RSA（crypto.c の rsa_generate / rsa_apply の移植） ---
//
// C の実装はパディングなしの生の冪乗（m^e mod n）で、バイト列は
// ビッグエンディアン。鍵生成は 512 ビット素数を 2 つ作り、
// e = 65537、d = e^-1 mod φ(n) を返す。素数は最上位 2 ビットを立てて
// （積が必ず 1024 ビットに届くように）選び、p ≡ 1 (mod 65537) の候補は
// 捨てる（C の prime() の判定に合わせた）。

var big65537 = big.NewInt(65537)

// rsaGenerate は modulus と秘密指数を 128 バイトのビッグエンディアンで返す。
func rsaGenerate() (modulus, priv []byte, err error) {
	for {
		p, err := rsaPrime()
		if err != nil {
			return nil, nil, err
		}
		q, err := rsaPrime()
		if err != nil {
			return nil, nil, err
		}
		if p.Cmp(q) == 0 {
			continue
		}
		n := new(big.Int).Mul(p, q)
		one := big.NewInt(1)
		phi := new(big.Int).Mul(new(big.Int).Sub(p, one), new(big.Int).Sub(q, one))
		d := new(big.Int).ModInverse(big65537, phi)
		if d == nil {
			continue // e と φ が互いに素でない組み合わせは作り直す
		}
		return pad128(n), pad128(d), nil
	}
}

// rsaPrime は最上位 2 ビットが立った 512 ビット素数を作る。
func rsaPrime() (*big.Int, error) {
	buf := make([]byte, 64)
	for {
		if _, err := rand.Read(buf); err != nil {
			return nil, err
		}
		buf[0] |= 0xc0 // 値が 3*2^510 以上になるように
		buf[63] |= 0x01
		c := new(big.Int).SetBytes(buf)
		// C の prime(): 65537 で割って 1 余る素数は e と相性が悪いので捨てる
		if new(big.Int).Mod(c, big65537).Cmp(big.NewInt(1)) == 0 {
			continue
		}
		if c.ProbablyPrime(64) {
			return c, nil
		}
	}
}

// rsaApply は input^exponent mod modulus（生 RSA）を計算する。
// C の rsa_apply の受け付け条件（n が奇数・最上位ビットが立つ・input < n）
// もそのまま真似る。
func rsaApply(input, exponent, modulus []byte) ([]byte, error) {
	a := new(big.Int).SetBytes(input)
	e := new(big.Int).SetBytes(exponent)
	n := new(big.Int).SetBytes(modulus)
	if n.Bit(0) == 0 || n.BitLen() < 1024 || a.Cmp(n) >= 0 {
		return nil, errors.New("RSA の入力が不正")
	}
	return pad128(new(big.Int).Exp(a, e, n)), nil
}

// pad128 は x を 128 バイトのビッグエンディアンに詰める。
func pad128(x *big.Int) []byte {
	b := x.Bytes()
	out := make([]byte, 128)
	copy(out[128-len(b):], b)
	return out
}
