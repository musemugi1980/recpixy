package pixy

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

// fakeTransport は BulkWrite を記録し、BulkRead では用意した応答を返す。
type fakeTransport struct {
	writes    [][]byte
	responses [][]byte // EP ごとに返す応答の列
	readEP    []uint8
}

func (f *fakeTransport) BulkWrite(ep uint8, data []byte, timeoutMS uint32) (int, error) {
	f.writes = append(f.writes, append([]byte(nil), data...))
	return len(data), nil
}

func (f *fakeTransport) BulkRead(ep uint8, length int, timeoutMS uint32) ([]byte, error) {
	f.readEP = append(f.readEP, ep)
	if len(f.responses) == 0 {
		return nil, errors.New("応答が用意されていない")
	}
	r := f.responses[0]
	f.responses = f.responses[1:]
	if len(r) > length {
		r = r[:length]
	}
	return r, nil
}

// plainResponse は nonce/暗号化なしの応答パケットを組む。
func plainResponse(seq, status uint8, payload []byte) []byte {
	b := make([]byte, 2+6+len(payload))
	b[1] = seq
	b[2] = status
	binary.LittleEndian.PutUint32(b[3:], uint32(len(payload)))
	var sum byte
	for i := 0; i < 7; i++ {
		sum += b[i]
	}
	b[7] = sum
	copy(b[8:], payload)
	return b
}

func TestCommandPlainFraming(t *testing.T) {
	f := &fakeTransport{responses: [][]byte{plainResponse(1, 0, []byte("xyz"))}}
	d := New(f)
	out, err := d.Command(0x55, []byte("abcd"), 0)
	if err != nil {
		t.Fatalf("Command: %v", err)
	}
	if string(out) != "xyz" {
		t.Errorf("応答ペイロード = %q", out)
	}
	if len(f.writes) != 1 {
		t.Fatalf("書き込み回数 = %d", len(f.writes))
	}
	w := f.writes[0]
	// [flags=0, seq=1, op, 長さ LE32, チェックサム, payload]
	want := []byte{0x00, 0x01, 0x55, 4, 0, 0, 0, 0x00, 'a', 'b', 'c', 'd'}
	var sum byte
	for i := 0; i < 7; i++ {
		sum += want[i]
	}
	want[7] = sum
	if !bytes.Equal(w, want) {
		t.Errorf("要求パケット = % x, want % x", w, want)
	}
	if len(f.readEP) != 1 || f.readEP[0] != 0x86 {
		t.Errorf("応答を読む EP = %v", f.readEP)
	}
}

func TestCommandStatusError(t *testing.T) {
	f := &fakeTransport{responses: [][]byte{plainResponse(1, 3, nil)}}
	d := New(f)
	if _, err := d.Command(0x55, nil, 0); err == nil {
		t.Error("ステータス 3 の応答をエラーにしなかった")
	}
}

func TestCommandChecksumMismatch(t *testing.T) {
	r := plainResponse(1, 0, []byte("xyz"))
	r[7] ^= 0xff
	f := &fakeTransport{responses: [][]byte{r}}
	d := New(f)
	if _, err := d.Command(0x55, nil, 0); err == nil {
		t.Error("チェックサム不一致をエラーにしなかった")
	}
}

// nonce 付き暗号化コマンド（flags 0xc0）の往復と、2 回目のコマンドで
// CTR のカウンタが続くことを確かめる。
func TestCommandCTRChaining(t *testing.T) {
	key := [16]byte{0x10, 0x32, 0x54, 0x76, 0x98, 0xba, 0xdc, 0xfe,
		0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef}

	// 1 回目の応答: nonce R 付きで暗号化されたもの
	respNonce := [16]byte{0xa0, 0xa1, 0xa2, 0xa3, 0xa4, 0xa5, 0xa6, 0xa7,
		0xa8, 0xa9, 0xaa, 0xab, 0xac, 0xad, 0xae, 0xaf}
	plain := make([]byte, 18+6+3)
	plain[0] = 0xc0
	copy(plain[1:], respNonce[:])
	plain[17] = 1 // seq
	plain[18] = 0 // status
	binary.LittleEndian.PutUint32(plain[19:], 3)
	var sum byte
	for i := 0; i < 23; i++ {
		sum += plain[i]
	}
	plain[23] = sum
	copy(plain[24:], "abc")
	enc, err := newCTR(key[:], respNonce[:], 8)
	if err != nil {
		t.Fatal(err)
	}
	body := append([]byte(nil), plain[18:]...)
	enc.xor(body)
	resp1 := append(append([]byte(nil), plain[:18]...), body...)

	f := &fakeTransport{responses: [][]byte{resp1, plainResponse(2, 0, nil)}}
	d := New(f)
	d.key = key

	out, err := d.Command(0x21, []byte("hello"), 0xc0)
	if err != nil {
		t.Fatalf("1 回目の Command: %v", err)
	}
	if string(out) != "abc" {
		t.Errorf("応答ペイロード = %q", out)
	}
	w := f.writes[0]
	if w[0] != 0xc0 {
		t.Fatalf("flags = %02x", w[0])
	}
	nonce := w[1:17]
	// 要求の暗号化範囲を nonce で復号すると、平文ヘッダが見えるはず
	dec, err := newCTR(key[:], nonce, 8)
	if err != nil {
		t.Fatal(err)
	}
	plainReq := append([]byte(nil), w[18:]...)
	dec.xor(plainReq)
	// 暗号化範囲は off から: [op, 長さ LE32, チェックサム, payload...]
	// （seq は off-1 なので範囲の外）
	if plainReq[0] != 0x21 {
		t.Errorf("復号した要求ヘッダ = % x", plainReq[:6])
	}
	if got := binary.LittleEndian.Uint32(plainReq[1:]); got != 5 {
		t.Errorf("要求の長さ = %d", got)
	}
	sum = 0
	full := append(append([]byte(nil), w[:18]...), plainReq...)
	for i := 0; i < 23; i++ {
		sum += full[i]
	}
	if sum != plainReq[5] {
		t.Errorf("要求のチェックサム = %02x, want %02x", plainReq[5], sum)
	}
	if !bytes.Equal(plainReq[6:11], []byte("hello")) {
		t.Errorf("要求ペイロード = %q", plainReq[6:11])
	}

	// 2 回目（flags 0x80、nonce なし）は 1 回目の続きのカウンタで暗号化される
	txAfter := d.tx
	if _, err := d.Command(0x22, []byte("world!"), 0x80); err != nil {
		t.Fatalf("2 回目の Command: %v", err)
	}
	w2 := f.writes[1]
	if w2[0] != 0x80 {
		t.Fatalf("2 回目の flags = %02x", w2[0])
	}
	dec2, err := newCTR(key[:], txAfter[:], 8)
	if err != nil {
		t.Fatal(err)
	}
	plain2 := append([]byte(nil), w2[2:]...)
	dec2.xor(plain2)
	if plain2[0] != 0x22 || !bytes.Equal(plain2[6:12], []byte("world!")) {
		t.Errorf("2 回目の復号結果 = % x", plain2)
	}
}
