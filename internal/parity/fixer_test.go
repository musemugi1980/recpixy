package parity_test

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/musemugi1980/reccommon/bcas"
	"recpixy/internal/multi2"
	"recpixy/internal/parity"
)

// 合成した TS（PAT/PMT/ECM + スクランブルした映像・音声）で、
// parity の確定・切り替わり・フラグの書き戻しを通しで確かめる。
// 鍵のチェーンは実放送と同じ形（ECM1 は odd だけ差し替える）。

const (
	pmtPID   = 0x0101
	ecmPID   = 0x0901
	videoPID = 0x0100
	audioPID = 0x0110
)

var (
	sysKey  = [32]byte{0x36, 0x31, 0x04, 0x66, 0x4b, 0x17, 0xea, 0x5c, 0x32, 0xdf, 0x9c, 0xf5, 0xc4, 0xc3, 0x6c, 0x1b, 0xec, 0x99, 0x39, 0x21, 0x68, 0x9d, 0x4b, 0xb7, 0xb7, 0x4e, 0x40, 0x84, 0x0d, 0x2e, 0x7d, 0x98}
	cbcInit = [8]byte{0xfe, 0x27, 0x19, 0x99, 0x19, 0x69, 0x09, 0x11}
	oddA    = [8]byte{0x6b, 0xf6, 0xfa, 0x63, 0x39, 0xcc, 0xa3, 0xea}
	evenA   = [8]byte{0x46, 0xb8, 0x1e, 0xe5, 0xe5, 0x75, 0x90, 0xe1}
	oddB    = [8]byte{0x0b, 0x82, 0xf6, 0xb3, 0xcb, 0xd4, 0x6b, 0xfb}
)

func crc32MPEG(b []byte) uint32 {
	crc := uint32(0xffffffff)
	for _, v := range b {
		crc ^= uint32(v) << 24
		for i := 0; i < 8; i++ {
			if crc&0x80000000 != 0 {
				crc = crc<<1 ^ 0x04c11db7
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func section(tableID byte, body []byte) []byte {
	secLen := len(body) + 4 // CRC ぶん
	out := []byte{tableID, 0xb0 | byte(secLen>>8&0x0f), byte(secLen)}
	out = append(out, body...)
	crc := crc32MPEG(out)
	return append(out, byte(crc>>24), byte(crc>>16), byte(crc>>8), byte(crc))
}

func patSection() []byte {
	body := []byte{0x00, 0x01, 0xc1, 0x00, 0x00} // tsid, flags, sec, last
	body = append(body, 0x00, 0x01, byte(0xe0|(pmtPID>>8&0x1f)), byte(pmtPID&0xff))
	return section(0x00, body)
}

func pmtSection() []byte {
	body := []byte{0x00, 0x01, 0xc1, 0x00, 0x00} // program, flags, sec, last
	body = append(body, byte(0xe0|(videoPID>>8&0x1f)), byte(videoPID&0xff)) // PCR PID
	caDesc := []byte{0x09, 0x04, 0x00, 0x05, byte(0xe0|(ecmPID>>8&0x1f)), byte(ecmPID&0xff)}
	body = append(body, byte(len(caDesc)>>8), byte(len(caDesc)))
	body = append(body, caDesc...)
	// 映像 ES
	body = append(body, 0x1b, byte(0xe0|(videoPID>>8&0x1f)), byte(videoPID&0xff), 0x00, 0x00)
	// 音声 ES
	body = append(body, 0x0f, byte(0xe0|(audioPID>>8&0x1f)), byte(audioPID&0xff), 0x00, 0x00)
	return section(0x02, body)
}

// ecmSection は中身（[8:len-4] の部分）が content になる ECM セクション。
func ecmSection(content []byte) []byte {
	body := []byte{0x00, 0x05, 0x00, 0x00, 0x00} // [3:8] のヘッダ相当
	body = append(body, content...)
	return section(0x82, body)
}

var ccCounter = map[int]int{}

func packet(pid int, pusi bool, payload []byte) []byte {
	pkt := make([]byte, 188)
	pkt[0] = 0x47
	if pusi {
		pkt[1] = 0x40
	}
	pkt[1] |= byte(pid >> 8 & 0x1f)
	pkt[2] = byte(pid)
	cc := ccCounter[pid]
	ccCounter[pid] = cc + 1
	pkt[3] = 0x10 | byte(cc&0x0f)
	pl := pkt[4:]
	for i := range pl {
		pl[i] = 0xff
	}
	copy(pl, payload)
	return pkt
}

// sectionPacket はセクションを 1 パケット（PUSI、ポインタ 0）に載せる。
func sectionPacket(pid int, sec []byte) []byte {
	payload := append([]byte{0x00}, sec...)
	return packet(pid, true, payload)
}

// scrambledPacket は payload を鍵で暗号化した ES パケットを作る。
func scrambledPacket(pid int, pusi bool, plain []byte, key [8]byte) []byte {
	m := multi2.NewMulti2(sysKey, cbcInit)
	m.SetScrambleKey(key)
	buf := append([]byte(nil), plain...)
	m.Encrypt(buf)
	return packet(pid, pusi, buf)
}

func pesPayload(sid byte, seed int) []byte {
	p := make([]byte, 184)
	p[0], p[1], p[2], p[3] = 0x00, 0x00, 0x01, sid
	for i := 4; i < len(p); i++ {
		p[i] = byte(seed + i*7)
	}
	return p
}

func TestFixerRestoresParity(t *testing.T) {
	ccCounter = map[int]int{}
	ecm0 := ecmSection([]byte("ECM-CONTENT-0000000000000000A"))
	ecm1 := ecmSection([]byte("ECM-CONTENT-0000000000000000B"))
	keys := map[string][2][8]byte{
		string(bcas.ECMContent(ecm0)): {oddA, evenA},
		string(bcas.ECMContent(ecm1)): {oddB, evenA},
	}
	relay := func(apdu []byte) ([]byte, error) {
		if len(apdu) < 6 || apdu[0] != 0x90 || apdu[1] != 0x34 {
			return nil, fmt.Errorf("ECM 以外の APDU が来た: % x", apdu)
		}
		content := string(apdu[5 : len(apdu)-1])
		pair, ok := keys[content]
		if !ok {
			return nil, fmt.Errorf("知らない ECM: %q", content)
		}
		resp := make([]byte, 25)
		resp[4], resp[5] = 0x08, 0x00
		copy(resp[6:14], pair[0][:])
		copy(resp[14:22], pair[1][:])
		resp[23], resp[24] = 0x90, 0x00
		return resp, nil
	}

	var out bytes.Buffer
	fixer := parity.New(bcas.CardInit{SystemKey: sysKey, CBCInit: cbcInit}, relay,
		func(p []byte) error { _, err := out.Write(p); return err })

	// 入力ストリームと、期待する tsc（パケット番号 → 値）を組み立てる。
	var in [][]byte
	want := map[int]int{}    // ES パケットの期待 tsc。それ以外は 0。
	plains := map[int][]byte{} // ES パケットの平文ペイロード（復号の照合用）
	add := func(pkt []byte, tsc int) {
		if tsc >= 0 {
			want[len(in)] = tsc
		}
		in = append(in, pkt)
	}
	unit := func(pid int, sid byte, key [8]byte, tsc int, seed int) {
		p1 := pesPayload(sid, seed)
		plains[len(in)] = p1
		add(scrambledPacket(pid, true, p1, key), tsc)
		p2 := pesPayload(0x00, seed+1)
		plains[len(in)] = p2
		add(scrambledPacket(pid, false, p2, key), tsc)
	}
	add(sectionPacket(0, patSection()), -1)
	add(sectionPacket(pmtPID, pmtSection()), -1)
	// ECM が届く前に来た unit も、アンカー確定後に同じ parity で
	// 出なければならない（実機で踏んだ初期バッファの取りこぼし対策）。
	unit(videoPID, 0xe0, oddA, 3, 90)
	unit(videoPID, 0xe0, oddA, 3, 91)
	add(sectionPacket(ecmPID, ecm0), -1)
	// 期間 1: pair0 の odd
	for i := 0; i < 3; i++ {
		unit(videoPID, 0xe0, oddA, 3, i)
	}
	unit(audioPID, 0xc0, oddA, 3, 40)
	add(packet(0x1fff, false, nil), -1)
	add(sectionPacket(ecmPID, ecm1), -1)
	// 期間 2: pair0 の even
	for i := 0; i < 3; i++ {
		unit(videoPID, 0xe0, evenA, 2, 10+i)
	}
	// 期間 3: pair1 の odd
	for i := 0; i < 3; i++ {
		unit(videoPID, 0xe0, oddB, 3, 20+i)
	}

	for _, pkt := range in {
		if err := fixer.Feed(pkt); err != nil {
			t.Fatal(err)
		}
	}
	if err := fixer.Close(); err != nil {
		t.Fatal(err)
	}

	got := out.Bytes()
	if len(got) != len(in)*188 {
		t.Fatalf("出力バイト数 %d, want %d", len(got), len(in)*188)
	}
	for i := range in {
		p := got[i*188 : (i+1)*188]
		if p[0] != 0x47 {
			t.Fatalf("packet %d: sync が無い", i)
		}
		tsc := int(p[3] >> 6)
		wantTSC := 0
		if v, ok := want[i]; ok {
			wantTSC = v
		}
		if tsc != wantTSC {
			t.Errorf("packet %d (PID 0x%03x): tsc %d, want %d", i, (int(p[1]&0x1f)<<8)|int(p[2]), tsc, wantTSC)
		}
	}
	st := fixer.Stats()
	if !st.Anchored {
		t.Error("Anchored が偽")
	}
	if st.Flips != 2 {
		t.Errorf("Flips %d, want 2", st.Flips)
	}
	if st.RelayOK != 2 {
		t.Errorf("RelayOK %d, want 2", st.RelayOK)
	}
	if st.Uncertain != 0 {
		t.Errorf("Uncertain %d, want 0", st.Uncertain)
	}

	// 仕上げ: フラグが指す parity の鍵で復号すると、平文に戻ること。
	// odd は期間で A→B に変わるので、tsc=3 では両方を試し、
	// 平文と一致する方があることを見る（＝フラグの parity が正しい）。
	for i, plain := range plains {
		p := got[i*188 : (i+1)*188]
		tsc := p[3] >> 6
		var cands [][8]byte
		if tsc == 3 {
			cands = [][8]byte{oddA, oddB}
		} else {
			cands = [][8]byte{evenA}
		}
		matched := false
		for _, key := range cands {
			m := multi2.NewMulti2(sysKey, cbcInit)
			m.SetScrambleKey(key)
			buf := append([]byte(nil), p[4:]...)
			m.Decrypt(buf)
			if bytes.Equal(buf, plain) {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("packet %d: フラグ (tsc=%d) の鍵で平文に戻らない", i, tsc)
		}
	}
}
