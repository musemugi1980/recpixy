package bcas

import (
	"encoding/binary"
	"fmt"
)

// INT（初期設定条件、CLA 0x90 / INS 0x30）の APDU と応答の読み取り。
// 切り方は denpa の internal/card の ParseINT と同じ:
//   - 返り値は応答 [4:6]（BE）で、B-CAS なら 0x2100
//   - CA システム ID は [6:8]
//   - システム鍵（32 バイト）は [16:48]
//   - CBC 初期値（8 バイト）は [48:56]

// INTAPDU は初期設定条件の取得（90 30 00 00 00）。
var INTAPDU = []byte{0x90, 0x30, 0x00, 0x00, 0x00}

// CardInit は INT の応答から読んだ、MULTI2 に必要な初期値。
type CardInit struct {
	CASystemID uint16
	SystemKey  [32]byte
	CBCInit    [8]byte
}

// ParseINT は INT の応答を読む。返り値が 0x2100 でなければエラー。
func ParseINT(resp []byte) (CardInit, error) {
	var info CardInit
	if len(resp) < 57 {
		return info, fmt.Errorf("INT の応答が短い: %d バイト", len(resp))
	}
	if code := binary.BigEndian.Uint16(resp[4:]); code != 0x2100 {
		return info, fmt.Errorf("B-CAS ではない (INT の返り値 0x%04x)", code)
	}
	info.CASystemID = binary.BigEndian.Uint16(resp[6:])
	copy(info.SystemKey[:], resp[16:48])
	copy(info.CBCInit[:], resp[48:56])
	return info, nil
}
