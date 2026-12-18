package pixy

import (
	"bytes"
	"testing"
)

func TestExpandChunk(t *testing.T) {
	// 0x01: bit0 だけ 1 → 先頭ペアが (01,03)、残りは (00,02)
	got := ExpandChunk([]byte{0x01})
	want := []byte{1, 3, 0, 2, 0, 2, 0, 2, 0, 2, 0, 2, 0, 2, 0, 2}
	if !bytes.Equal(got, want) {
		t.Errorf("0x01 の展開 = %v, want %v", got, want)
	}
	// 0x80: bit7 だけ 1 → 最後のペアが (01,03)
	got = ExpandChunk([]byte{0x80})
	want = []byte{0, 2, 0, 2, 0, 2, 0, 2, 0, 2, 0, 2, 0, 2, 1, 3}
	if !bytes.Equal(got, want) {
		t.Errorf("0x80 の展開 = %v, want %v", got, want)
	}
	// 0xff は全部 (01,03)、0x00 は全部 (00,02)
	for i, b := range ExpandChunk([]byte{0xff, 0x00}) {
		want := byte(2)
		if i < 16 {
			want = 1 + byte(i%2)*2 // 1,3,1,3...
		} else if i%2 == 1 {
			want = 2
		} else {
			want = 0
		}
		if b != want {
			t.Errorf("位置 %d = %d, want %d", i, b, want)
		}
	}
	if len(ExpandChunk(make([]byte, 699673))) != 699673*16 {
		t.Error("実ビットストリームの大きさで 16 倍にならない")
	}
}
