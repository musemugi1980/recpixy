package bcas

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// buildSection は table_id と本体から CRC つきのセクションを組む。
func buildSection(tableID byte, body []byte) []byte {
	secLen := len(body) + 4
	sec := []byte{tableID, 0xb0 | byte((secLen>>8)&0x0f), byte(secLen)}
	sec = append(sec, body...)
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32MPEG(sec))
	return append(sec, crc[:]...)
}

// buildPacket はペイロードを 1 パケットに詰める（余りは 0xff）。
func buildPacket(pid int, payload []byte) []byte {
	pkt := make([]byte, packetSize)
	for i := range pkt {
		pkt[i] = 0xff
	}
	pkt[0] = 0x47
	pkt[1] = 0x40 | byte((pid>>8)&0x1f)
	pkt[2] = byte(pid)
	pkt[3] = 0x10
	copy(pkt[4:], payload)
	return pkt
}

func sectionPacket(pid int, section []byte) []byte {
	return buildPacket(pid, append([]byte{0x00}, section...))
}

// synthPAT は PMT の PID が 0x100 の PAT。
func synthPAT() []byte {
	return buildSection(0x00, []byte{
		0x00, 0x01, // transport_stream_id
		0xc1, 0x00, 0x00, // 版数・セクション番号
		0x00, 0x01, 0xe1, 0x00, // 番組 1 → PMT PID 0x100
	})
}

// synthPMT は番組全体の CA 記述子で ECM PID 0x200 を指す PMT。
func synthPMT(withCA bool) []byte {
	body := []byte{
		0x00, 0x01, // program_number
		0xc1, 0x00, 0x00, // 版数・セクション番号
		0xe1, 0x01, // PCR PID 0x101
	}
	if withCA {
		body = append(body, 0xf0, 0x06)                         // program_info_length = 6
		body = append(body, 0x09, 0x04, 0x00, 0x05, 0xe2, 0x00) // CA: system 0x0005, PID 0x200
	} else {
		body = append(body, 0xf0, 0x00)
	}
	body = append(body,
		0x1b, 0xe1, 0x01, 0xf0, 0x00) // ES: 映像 PID 0x101、記述子なし
	return buildSection(0x02, body)
}

// synthECM は中身が実機 APDU の中身と一致する ECM セクション。
func synthECM(t *testing.T) []byte {
	apdu := mustHex(t, capturedECMAPDU)
	content := apdu[5 : len(apdu)-1]
	body := []byte{0x01, 0x02, 0x03, 0x04, 0x05} // セクション先頭 8 バイトの残り
	body = append(body, content...)
	return buildSection(0x82, body)
}

func TestECMFinderFindsECM(t *testing.T) {
	ecm := synthECM(t)
	var stream []byte
	stream = append(stream, sectionPacket(0x000, synthPAT())...)
	stream = append(stream, sectionPacket(0x100, synthPMT(true))...)
	// 関係ないパケットを挟む
	stream = append(stream, buildPacket(0x101, []byte{0x00, 0x00, 0x01})...)
	stream = append(stream, sectionPacket(0x200, ecm)...)

	f := NewECMFinder()
	// パケットの途中で割って渡しても組み上がること。
	f.Feed(stream[:100])
	if f.Found() {
		t.Fatal("PAT しか渡していないのに見つかったことになっている")
	}
	f.Feed(stream[100:])
	if !f.Found() {
		t.Fatal("ECM が見つからない")
	}
	if !bytes.Equal(f.ECM(), ecm) {
		t.Errorf("ECM セクション = %x\n期待 = %x", f.ECM(), ecm)
	}
	// 見つけた ECM から組む APDU は実機のものと一致するはず。
	apdu, err := BuildECMAPDU(f.ECM())
	if err != nil {
		t.Fatalf("BuildECMAPDU: %v", err)
	}
	if want := mustHex(t, capturedECMAPDU); !bytes.Equal(apdu, want) {
		t.Errorf("APDU = %x\n期待 = %x", apdu, want)
	}
}

func TestECMFinderNoCADescriptor(t *testing.T) {
	var stream []byte
	stream = append(stream, sectionPacket(0x000, synthPAT())...)
	stream = append(stream, sectionPacket(0x100, synthPMT(false))...)
	stream = append(stream, sectionPacket(0x200, synthECM(t))...)
	f := NewECMFinder()
	f.Feed(stream)
	if f.Found() {
		t.Error("CA 記述子が無いのに ECM が見つかったことになっている")
	}
}

func TestECMFinderBadCRC(t *testing.T) {
	ecm := synthECM(t)
	ecm[len(ecm)-1] ^= 0xff // CRC を壊す
	var stream []byte
	stream = append(stream, sectionPacket(0x000, synthPAT())...)
	stream = append(stream, sectionPacket(0x100, synthPMT(true))...)
	stream = append(stream, sectionPacket(0x200, ecm)...)
	f := NewECMFinder()
	f.Feed(stream)
	if f.Found() {
		t.Error("CRC の合わないセクションを拾っている")
	}
}
