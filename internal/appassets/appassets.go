// Package appassets は公式アプリ StationTV LE 2.3.3.1 から DT181 の
// バンドル素材を組み立てる。pix-userland の tools/prepare-assets.py の
// 移植で、pix-userland のファームウェアバンドルを経由せずに済む。
//
// 素材の出どころはすべてユーザーの公式アプリの中:
//   - fpga: PDLayerPixy の __cstring に Base64 で埋め込まれた
//     ビットストリーム（ファイルオフセット 0x37ac59、932,900 文字）
//   - bootstrap: PDLayerPixy の仮想アドレス
//     0x14a4bd+0x10ce98f から読む 16 バイト
//   - validation: アプリ内のフレームワーク／プラグイン 24 ファイルの
//     MD5（16 バイト）に Contents/Resources/tag.dat（48 バイト）を
//     連結した 64 バイト
package appassets

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"recpixy/internal/bundle"
)

// pdSHA256 は対応する PDLayerPixy（StationTV LE 2.3.3.1）の SHA-256。
// prepare-assets.py の PD_SHA256 と同じゲート。
const pdSHA256 = "c10c313ede85952d261f787af9b1084cd101292e6c1e11dfd46b446ad7d4e190"

// Base64 埋め込みビットストリームの位置と長さ（PDLayerPixy 内）。
const (
	base64Offset = 0x37ac59
	base64Length = 932900
)

// bootstrapAddr は prepare-assets.py が読む仮想アドレス（0x14a4bd+0x10ce98f）。
const bootstrapAddr = 0x14a4bd + 0x10ce98f

// tagSize は Contents/Resources/tag.dat の大きさ。
const tagSize = 48

// frameworks と plugins は prepare-assets.py の FRAMEWORKS / PLUGINS を
// そのまま写したもの。validation の MD5 はこの順序でファイルを連結する。
var frameworks = []string{
	"AliasFile", "CorePixy", "LoginItemsManager", "LogUtility",
	"PDLayerPixy", "Pixy", "PixyGraph", "px_mpegvd", "SerialKeyUtility",
	"SkinManager", "Sparkle", "TSReceiver", "TVCore", "WDLibrary",
}

var plugins = []string{
	"AACDec", "AudioOutputter", "DataSource", "DefaultPixy",
	"OpenGLViewVideoOutputter", "TSDemuxer", "TSFileSource",
	"TSRecorder", "VideoDec",
}

// mappedBytes は Mach-O（32 ビット、リトルエンディアン）のロードコマンドを
// たどり、仮想アドレス address から size バイトをファイル内容として返す。
// prepare-assets.py の mapped_bytes の移植。
func mappedBytes(bin []byte, address, size uint32) ([]byte, error) {
	if len(bin) < 4 || !bytes.Equal(bin[:4], []byte{0xce, 0xfa, 0xed, 0xfe}) {
		return nil, fmt.Errorf("32 ビットリトルエンディアンの Mach-O ではない")
	}
	if len(bin) < 28 {
		return nil, fmt.Errorf("Mach-O ヘッダが短い: %d バイト", len(bin))
	}
	ncmds := binary.LittleEndian.Uint32(bin[16:])
	offset := 28
	for i := uint32(0); i < ncmds; i++ {
		if offset+8 > len(bin) {
			return nil, fmt.Errorf("ロードコマンドがファイル末尾を越えた (offset %d)", offset)
		}
		command := binary.LittleEndian.Uint32(bin[offset:])
		length := binary.LittleEndian.Uint32(bin[offset+4:])
		if command == 1 { // LC_SEGMENT
			if offset+40 > len(bin) {
				return nil, fmt.Errorf("LC_SEGMENT がファイル末尾を越えた (offset %d)", offset)
			}
			// offset+8 から: segname[16], vmaddr, vmsize, fileoff, filesize
			vmaddr := binary.LittleEndian.Uint32(bin[offset+24:])
			fileoff := binary.LittleEndian.Uint32(bin[offset+32:])
			filesize := binary.LittleEndian.Uint32(bin[offset+36:])
			if vmaddr <= address && address+size <= vmaddr+filesize {
				start := int(fileoff + address - vmaddr)
				if start < 0 || start+int(size) > len(bin) {
					return nil, fmt.Errorf("アドレス 0x%x がファイル範囲外", address)
				}
				return append([]byte(nil), bin[start:start+int(size)]...), nil
			}
		}
		offset += int(length)
	}
	return nil, fmt.Errorf("アドレス 0x%x はファイルに裏付けされたセグメントの外", address)
}

// BuildBundle は StationTV LE.app の場所からバンドルを組み立てる。
// 返す Bundle は bundle.Pack で検証済み（セクションごとの大きさと
// SHA-256 が pix-userland の manifest と一致すること）まで確認する。
func BuildBundle(appDir string) (*bundle.Bundle, error) {
	pdDir := filepath.Join(appDir, "Contents", "Frameworks",
		"PDLayerPixy.framework", "Versions", "A")
	binary, err := os.ReadFile(filepath.Join(pdDir, "PDLayerPixy"))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(binary)
	if hex.EncodeToString(sum[:]) != pdSHA256 {
		return nil, fmt.Errorf("対応する StationTV LE 2.3.3.1 の PDLayerPixy ではない (sha256 %s)",
			hex.EncodeToString(sum[:]))
	}

	// fpga: __cstring の Base64 をデコードする。
	if len(binary) < base64Offset+base64Length {
		return nil, fmt.Errorf("PDLayerPixy が Base64 埋め込みより短い: %d バイト", len(binary))
	}
	fpga, err := base64.StdEncoding.DecodeString(
		string(binary[base64Offset : base64Offset+base64Length]))
	if err != nil {
		return nil, fmt.Errorf("埋め込み Base64 のデコード: %w", err)
	}
	if len(fpga) != bundle.FPGASize {
		return nil, fmt.Errorf("ビットストリームの大きさが違う: %d (期待 %d)", len(fpga), bundle.FPGASize)
	}

	// bootstrap: 仮想アドレスから読む。
	bootstrap, err := mappedBytes(binary, bootstrapAddr, bundle.BootstrapSize)
	if err != nil {
		return nil, fmt.Errorf("bootstrap: %w", err)
	}

	// validation: 24 ファイルの MD5 + tag.dat。
	paths := make([]string, 0, len(frameworks)+1+len(plugins))
	for _, n := range frameworks {
		paths = append(paths, filepath.Join(appDir, "Contents", "Frameworks",
			n+".framework", "Versions", "A", n))
	}
	paths = append(paths, filepath.Join(appDir, "Contents", "Resources",
		"PxMoveFilter.bundle", "Contents", "MacOS", "PxMoveFilter"))
	for _, n := range plugins {
		paths = append(paths, filepath.Join(pdDir, "Resources", "PixyPlugins",
			n+".pixy", "Contents", "MacOS", n))
	}
	digest := md5.New()
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		digest.Write(data)
	}
	tag, err := os.ReadFile(filepath.Join(appDir, "Contents", "Resources", "tag.dat"))
	if err != nil {
		return nil, err
	}
	if len(tag) != tagSize {
		return nil, fmt.Errorf("tag.dat の大きさが違う: %d (期待 %d)", len(tag), tagSize)
	}
	validation := digest.Sum(nil)
	validation = append(validation, tag...)

	b := &bundle.Bundle{FPGA: fpga, Bootstrap: bootstrap, Validation: validation}
	if _, err := bundle.Pack(b); err != nil {
		return nil, fmt.Errorf("組み立てたバンドルの検証: %w", err)
	}
	return b, nil
}
