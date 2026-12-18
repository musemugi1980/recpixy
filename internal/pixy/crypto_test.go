package pixy

import (
	"bytes"
	"math/big"
	"testing"
)

// RSA の鍵生成と、生の冪乗の往復（公開指数で暗号化→秘密指数で復号）。
func TestRSARoundTrip(t *testing.T) {
	mod, priv, err := rsaGenerate()
	if err != nil {
		t.Fatalf("rsaGenerate: %v", err)
	}
	if len(mod) != 128 || len(priv) != 128 {
		t.Fatalf("鍵の長さ: mod=%d priv=%d", len(mod), len(priv))
	}
	n := new(big.Int).SetBytes(mod)
	if n.BitLen() != 1024 {
		t.Errorf("modulus のビット長 = %d", n.BitLen())
	}
	// 適当なメッセージ（n 未満）
	msg := make([]byte, 128)
	for i := range msg {
		msg[i] = byte(i * 3)
	}
	msg[0] = 0x01
	eBytes := pad128(big.NewInt(65537))
	enc, err := rsaApply(msg, eBytes, mod)
	if err != nil {
		t.Fatalf("公開指数側 rsaApply: %v", err)
	}
	dec, err := rsaApply(enc, priv, mod)
	if err != nil {
		t.Fatalf("秘密指数側 rsaApply: %v", err)
	}
	if !bytes.Equal(dec, msg) {
		t.Error("RSA の往復で元に戻らない")
	}
	// n 以上の入力は C と同じく受けるべきでない
	if _, err := rsaApply(mod, eBytes, mod); err == nil {
		t.Error("input == n を受け付けてしまった")
	}
}
