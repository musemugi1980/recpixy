package bcas

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("16 進文字列が不正: %v", err)
	}
	return b
}

// ECM の往復とカード情報の応答のサンプル。形は実機の応答に合わせたが、
// ECM の中身、鍵、カード ID は実物ではなくダミーの値にしてある
// （実カードの ID や鍵をリポジトリに残さないため）。
// APDU は section[8:len-4] を中身にしたもので、応答の返り値は 0x0800、
// odd/even の鍵つき、SW は 9000。
const (
	sampleECMAPDU = "903400001e001e01000102030405060708090a0b0c0d0e0f101112131415161718191a00"
	sampleECMResp = "0015000008000102030405060708111213141516171801019000"
	// カード情報の応答のサンプル。番号は 1 件。
	sampleCardInfoResp = "000f00002100014d03000102030405d1759000"
)

func TestBuildECMAPDUFromSampleContent(t *testing.T) {
	apdu := mustHex(t, sampleECMAPDU)
	content := apdu[5 : len(apdu)-1]
	// 中身の前後に見出し 8 バイトと CRC 4 バイトを付けた合成セクションから
	// 組み直すと、実機で送った APDU と一致するはず。
	section := make([]byte, 0, 8+len(content)+4)
	section = append(section, 0x82, 0x80, 0x00, 0x01, 0x02, 0x03, 0x04, 0x05)
	section = append(section, content...)
	section = append(section, 0xde, 0xad, 0xbe, 0xef)
	got, err := BuildECMAPDU(section)
	if err != nil {
		t.Fatalf("BuildECMAPDU: %v", err)
	}
	if !bytes.Equal(got, apdu) {
		t.Errorf("APDU = %x\n期待 = %x", got, apdu)
	}
}

func TestBuildECMAPDUTable83(t *testing.T) {
	section := []byte{0x83, 0x80, 0x00, 0x01, 0x02, 0x03, 0x04, 0x05,
		0xaa, 0xbb, 0xcc, 0x01, 0x02, 0x03, 0x04}
	apdu, err := BuildECMAPDU(section)
	if err != nil {
		t.Fatalf("BuildECMAPDU: %v", err)
	}
	want := []byte{0x90, 0x34, 0x00, 0x00, 0x03, 0xaa, 0xbb, 0xcc, 0x00}
	if !bytes.Equal(apdu, want) {
		t.Errorf("APDU = %x, 期待 = %x", apdu, want)
	}
}

func TestBuildECMAPDUErrors(t *testing.T) {
	if _, err := BuildECMAPDU([]byte{0x84, 0x80, 0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0xaa, 0x01, 0x02, 0x03, 0x04}); err == nil {
		t.Error("table_id 0x84 はエラーになるはず")
	}
	if _, err := BuildECMAPDU([]byte{0x82, 0x80}); err == nil {
		t.Error("短すぎるセクションはエラーになるはず")
	}
	if _, err := BuildECMAPDU(nil); err == nil {
		t.Error("空はエラーになるはず")
	}
}

func TestParseECMResponseSample(t *testing.T) {
	resp := mustHex(t, sampleECMResp)
	ans, err := ParseECMResponse(resp)
	if err != nil {
		t.Fatalf("ParseECMResponse: %v", err)
	}
	if ans.Code != 0x0800 {
		t.Errorf("返り値 = 0x%04x, 期待 0x0800", ans.Code)
	}
	if !ans.HasKeys {
		t.Error("鍵が返ってきたことになっていない")
	}
	if want := mustHex(t, "0102030405060708"); !bytes.Equal(ans.Odd[:], want) {
		t.Errorf("odd = %x, 期待 %x", ans.Odd, want)
	}
	if want := mustHex(t, "1112131415161718"); !bytes.Equal(ans.Even[:], want) {
		t.Errorf("even = %x, 期待 %x", ans.Even, want)
	}
	if sw, ok := StatusWord(resp); !ok || sw != 0x9000 {
		t.Errorf("SW = 0x%04x (ok=%v), 期待 0x9000", sw, ok)
	}
}

func TestParseECMResponseNoKeys(t *testing.T) {
	// 返り値だけの短い応答は、鍵なしとして読めること。
	resp := []byte{0x00, 0x06, 0x00, 0x00, 0x80, 0x00, 0x90, 0x00}
	ans, err := ParseECMResponse(resp)
	if err != nil {
		t.Fatalf("ParseECMResponse: %v", err)
	}
	if ans.Code != 0x8000 {
		t.Errorf("返り値 = 0x%04x, 期待 0x8000", ans.Code)
	}
	if ans.HasKeys {
		t.Error("鍵が無いのに HasKeys が真")
	}
	if _, err := ParseECMResponse([]byte{0x00, 0x01}); err == nil {
		t.Error("短すぎる応答はエラーになるはず")
	}
}

func TestParseCardInfoSample(t *testing.T) {
	resp := mustHex(t, sampleCardInfoResp)
	info, err := ParseCardInfo(resp)
	if err != nil {
		t.Fatalf("ParseCardInfo: %v", err)
	}
	if len(info.IDs) != 1 {
		t.Fatalf("番号の件数 = %d, 期待 1", len(info.IDs))
	}
	if info.IDs[0] != 0x000102030405 {
		t.Errorf("番号 = 0x%012x, 期待 0x000102030405", info.IDs[0])
	}
	if sw, ok := StatusWord(resp); !ok || sw != 0x9000 {
		t.Errorf("SW = 0x%04x (ok=%v), 期待 0x9000", sw, ok)
	}
}

func TestParseCardInfoShort(t *testing.T) {
	if _, err := ParseCardInfo([]byte{0x00, 0x0f}); err == nil {
		t.Error("短すぎる応答はエラーになるはず")
	}
	// 件数 1 と言いながら本体が足りないものもエラー。
	bad := mustHex(t, "000f0000210001")
	if _, err := ParseCardInfo(bad); err == nil {
		t.Error("番号の本体が足りない応答はエラーになるはず")
	}
}
