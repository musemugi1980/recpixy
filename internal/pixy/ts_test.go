package pixy

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// CTR を分割して呼んでも、1 回で呼んだときと同じ列になり、
// IV がブロック数ぶん進むことを確かめる（transport.c の ctr_xor の性質）。
func TestCTRSplitAndAdvance(t *testing.T) {
	key := []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07,
		0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f}
	iv := []byte{0xf0, 0xe1, 0xd2, 0xc3, 0xb4, 0xa5, 0x96, 0x87,
		0x78, 0x69, 0x5a, 0x4b, 0x3c, 0x2d, 0x1e, 0x0f}
	data := bytes.Repeat([]byte{0x5a}, 40)

	one, err := newCTR(key, iv, 8)
	if err != nil {
		t.Fatal(err)
	}
	a := append([]byte(nil), data...)
	one.xor(a)

	two, err := newCTR(key, iv, 8)
	if err != nil {
		t.Fatal(err)
	}
	b := append([]byte(nil), data...)
	two.xor(b[:13]) // ブロック境界でない位置で区切る
	two.xor(b[13:])
	if !bytes.Equal(a, b) {
		t.Error("分割した XOR の結果が 1 回分と違う")
	}
	// 40 バイト = 3 ブロック消費 → IV の末尾 8 バイトが +3
	wantIV := append([]byte(nil), iv...)
	wantIV[15] += 3
	if one.IV() != [16]byte(wantIV) {
		t.Errorf("進んだ IV = % x, want % x", one.IV(), wantIV)
	}
	if two.IV() != one.IV() {
		t.Errorf("分割側の IV = % x", two.IV())
	}
}

// 合成した鍵テーブルとマーカーパケットで、スクランブルされた
// TS パケットが復号できることを確かめる。鍵の切替をまたいで
// CTR が続く（2 パケット連続）ことも見る。
func TestTSDecoderSynthetic(t *testing.T) {
	context := make([]byte, 32)
	for i := range context {
		context[i] = byte(0x40 + i)
	}
	var out bytes.Buffer
	d, err := NewTSDecoder(context, func(b []byte) error {
		out.Write(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 鍵テーブルを組む: count=1、[4:20] が kk を取り出す鍵、
	// [20:36] がテーブル復号の IV、[36:52] 鍵 ID、[52:68] 鍵。
	tableKey := []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88,
		0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff, 0x00}
	tableIV := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08,
		0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10}
	keyID := []byte{0xde, 0xad, 0xbe, 0xef, 0x00, 0x11, 0x22, 0x33,
		0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb}
	streamKey := []byte{0x0f, 0x1e, 0x2d, 0x3c, 0x4b, 0x5a, 0x69, 0x78,
		0x87, 0x96, 0xa5, 0xb4, 0xc3, 0xd2, 0xe1, 0xf0}

	kk, err := aesDecryptBlock(tableKey, d.encryptedKK[:])
	if err != nil {
		t.Fatal(err)
	}
	table := make([]byte, 158)
	binary.BigEndian.PutUint32(table, 1)
	copy(table[4:20], tableKey)
	copy(table[20:36], tableIV)
	copy(table[36:52], keyID)
	copy(table[52:68], streamKey)
	tc, err := newCTR(kk[:], tableIV, 16)
	if err != nil {
		t.Fatal(err)
	}
	tc.xor(table[36:68])

	frag := make([]byte, 188)
	copy(frag, markerHead)
	frag[7] = 0xf0 // フラグメント側
	copy(frag[8:24], tsMagic[:])
	binary.BigEndian.PutUint16(frag[26:], 0) // index
	binary.BigEndian.PutUint16(frag[28:], 0) // last
	copy(frag[30:], table)
	if err := d.Feed(frag); err != nil {
		t.Fatalf("フラグメントの Feed: %v", err)
	}
	if d.keyCount != 1 {
		t.Fatalf("keyCount = %d", d.keyCount)
	}

	// 鍵切替マーカー
	streamIV := []byte{0xaa, 0xbb, 0xcc, 0xdd, 0x11, 0x22, 0x33, 0x44,
		0x55, 0x66, 0x77, 0x88, 0x99, 0x00, 0x11, 0x22}
	act := make([]byte, 188)
	copy(act, markerHead)
	act[7] = 0x00 // 切替側（上位ニブルが 0xf でない）
	copy(act[8:24], tsMagic[:])
	copy(act[40:56], keyID)
	copy(act[56:72], streamIV)
	if err := d.Feed(act); err != nil {
		t.Fatalf("切替マーカーの Feed: %v", err)
	}
	if !d.active {
		t.Fatal("切替後に active になっていない")
	}

	// スクランブルされた TS パケットを 2 つ、CTR を続けて暗号化する
	plain := make([]byte, 2*188)
	for i := range 2 {
		p := plain[i*188:]
		p[0] = 0x47
		p[1] = 0x40
		p[2] = 0x00
		p[3] = 0x10 // スクランブルなしの形（暗号化前の素のパケット）
		for j := 4; j < 188; j++ {
			p[j] = byte(i*7 + j)
		}
	}
	enc, err := newCTR(streamKey, streamIV, 16)
	if err != nil {
		t.Fatal(err)
	}
	wire := append([]byte(nil), plain...)
	for i := range 2 {
		p := wire[i*188:]
		enc.xor(p[4:188])
		p[3] |= 0x40 // スクランブルビット（sc=1）
	}
	if err := d.Feed(wire); err != nil {
		t.Fatalf("データの Feed: %v", err)
	}
	if !bytes.Equal(out.Bytes(), plain) {
		t.Errorf("復号結果が元の TS と違う\n got % x...\nwant % x...", out.Bytes()[:32], plain[:32])
	}
	if d.Stats.Output != 2 || d.Stats.KeyTables != 1 || d.Stats.IVUpdates != 1 {
		t.Errorf("数え: %+v", d.Stats)
	}
}

// 同期が外れた入力（先頭が 0x47 でない塊）でも panic せず、
// 再同期して処理が続くことの回帰テスト。実機の長時間録画で踏んだ
// 「packet を 188 バイトに切ったまま再同期走査して範囲外」対策。
func TestTSDecoderResyncNoPanic(t *testing.T) {
	d, err := NewTSDecoder(make([]byte, 32), func(p []byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	// 0x47 でないゴミ 500 バイト + 同期の取れた通常パケット 4 つ。
	garbage := bytes.Repeat([]byte{0x11}, 500)
	var stream []byte
	stream = append(stream, garbage...)
	for i := 0; i < 4; i++ {
		pkt := make([]byte, tsSize)
		pkt[0] = 0x47
		pkt[1] = 0x40
		pkt[3] = 0x10
		stream = append(stream, pkt...)
	}
	if err := d.Feed(stream); err != nil {
		t.Fatalf("Feed: %v", err)
	}
	if d.Stats.Resync == 0 {
		t.Error("Resync が数えられていない")
	}
	// 小さい塊に分けて入れても panic しないこと。
	d2, err := NewTSDecoder(make([]byte, 32), func(p []byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(stream); i += 100 {
		end := i + 100
		if end > len(stream) {
			end = len(stream)
		}
		if err := d2.Feed(stream[i:end]); err != nil {
			t.Fatalf("Feed(分割 %d): %v", i, err)
		}
	}
}
