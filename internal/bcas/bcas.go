// Package bcas は B-CAS カードの APDU の組み立てと応答の読み取り、
// それと録画中 TS から ECM を探す抜き出しを持つ。
// APDU の形と応答の切り方は denpa の internal/card と同じ約束:
//   - カード情報: 90 32 00 00 00
//   - ECM: 90 34 00 00 Lc <ECM セクションの中身> 00
//     中身はセクションの先頭 8 バイトと末尾 CRC32 を除いた部分。
//   - ECM の応答: [4:6] が返り値（BE）、[6:14] が odd 鍵、[14:22] が even 鍵。
package bcas

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// CardInfoAPDU はカード情報取得（CLA 0x90 / INS 0x32）。
var CardInfoAPDU = []byte{0x90, 0x32, 0x00, 0x00, 0x00}

// StatusWord は応答の末尾 2 バイト（SW1 SW2）を返す。
// 応答が 2 バイトに満たなければ ok は偽。
func StatusWord(resp []byte) (uint16, bool) {
	if len(resp) < 2 {
		return 0, false
	}
	return binary.BigEndian.Uint16(resp[len(resp)-2:]), true
}

// CardInfo はカード情報（INS 0x32）の応答の読み取り。
type CardInfo struct {
	IDs []uint64 // カード番号（1 件につき 48 ビットの値）
}

// ParseCardInfo はカード情報の応答を読む（denpa の readInit の IDI の読み方）。
// 応答の [6] が番号の件数で、その後ろに 10 バイトずつ並ぶ。
// 1 件のうち 3〜8 バイト目（オフセット 2〜7）の 48 ビットが番号。
func ParseCardInfo(resp []byte) (CardInfo, error) {
	var info CardInfo
	if len(resp) < 7 {
		return info, errors.New("カード情報の応答が短い")
	}
	n := int(resp[6])
	for i := 0; i < n; i++ {
		entry := 7 + i*10
		if entry+10 > len(resp) {
			return info, errors.New("カード情報の応答が番号の数より短い")
		}
		var id uint64
		for j := 2; j < 8; j++ {
			id = id<<8 | uint64(resp[entry+j])
		}
		info.IDs = append(info.IDs, id)
	}
	return info, nil
}

// ECMContent は ECM セクションの中身を返す。
// 先頭 8 バイトの後ろから、末尾の CRC32 の手前まで（denpa の ECMPContent）。
func ECMContent(section []byte) []byte {
	if len(section) < 12 {
		return nil
	}
	return append([]byte(nil), section[8:len(section)-4]...)
}

// BuildECMAPDU は ECM セクション（table_id 0x82 / 0x83）から
// カードへ送る APDU を組む: 90 34 00 00 Lc <中身> 00。
func BuildECMAPDU(section []byte) ([]byte, error) {
	if len(section) == 0 {
		return nil, errors.New("ECM セクションが空")
	}
	if section[0] != 0x82 && section[0] != 0x83 {
		return nil, fmt.Errorf("ECM セクションではない (table_id 0x%02x)", section[0])
	}
	content := ECMContent(section)
	if len(content) == 0 {
		return nil, errors.New("ECM の中身が空")
	}
	if len(content) > 255 {
		return nil, fmt.Errorf("ECM の中身が長すぎる: %d バイト", len(content))
	}
	apdu := make([]byte, 0, len(content)+6)
	apdu = append(apdu, 0x90, 0x34, 0x00, 0x00, byte(len(content)))
	apdu = append(apdu, content...)
	apdu = append(apdu, 0x00)
	return apdu, nil
}

// ECMAnswer は ECM（INS 0x34）の応答の読み取り。
type ECMAnswer struct {
	Code    uint16  // 返り値（応答 [4:6]、BE）
	Odd     [8]byte // odd 鍵（応答 [6:14]）
	Even    [8]byte // even 鍵（応答 [14:22]）
	HasKeys bool    // 鍵 16 バイト（odd 8 + even 8）が返ってきたか
}

// ParseECMResponse は ECM の応答を読む（denpa の transmitEcm と同じ切り方）。
// 返り値だけ読めれば鍵が無くてもエラーにはしない（HasKeys で区別する）。
func ParseECMResponse(resp []byte) (ECMAnswer, error) {
	var ans ECMAnswer
	if len(resp) < 6 {
		return ans, fmt.Errorf("ECM の応答が短い: %d バイト", len(resp))
	}
	ans.Code = binary.BigEndian.Uint16(resp[4:])
	if len(resp) >= 22 {
		copy(ans.Odd[:], resp[6:14])
		copy(ans.Even[:], resp[14:22])
		ans.HasKeys = true
	}
	return ans, nil
}
