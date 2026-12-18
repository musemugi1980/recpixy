// Package bundle は pix-userland のファームウェアバンドル（形式 P181A1）を読む。
//
// 形式は pix-userland の tools/firmware_bundle.py が正:
// 先頭 8 バイトのマジック "P181A1\0\0"、続いて 3 つのセクション長
// （LE32、fpga / bootstrap / validation の順）、そのあとにセクション本体が
// 並ぶ。全体は 20 + 699673 + 16 + 64 = 699,773 バイト。
package bundle

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
)

// セクションの大きさと SHA-256 は pix-userland の firmware/manifest.json の値。
const (
	BundleSize     = 699773
	FPGASize       = 699673
	BootstrapSize  = 16
	ValidationSize = 64
)

var magic = []byte{'P', '1', '8', '1', 'A', '1', 0, 0}

// Bundle は読み終えたバンドルの中身。
type Bundle struct {
	FPGA       []byte // FPGA ビットストリーム（699,673 バイト）
	Bootstrap  []byte // セッションのブートストラップ（16 バイト）
	Validation []byte // 検証タグ（64 バイト）
}

// sectionHashes は manifest.json に記録されたセクションごとの SHA-256。
var sectionHashes = []struct {
	name string
	size int
	sha  string
}{
	{"fpga", FPGASize, "e481f33e9fa092593246330461ce9616be26938de4078a9a0157f8e13efd686e"},
	{"bootstrap", BootstrapSize, "d3d17f344c73a86c158a657cb646106c84fb397157b1141aae9dc70127b45426"},
	{"validation", ValidationSize, "21499c18a876951686ecb36829de7b26621428cba8d13d1e73bd7df8b10e4815"},
}

// Parse はバンドルのバイト列を検証してセクションに分ける。
// 大きさと各セクションの SHA-256 が manifest と合わないものは受け付けない。
func Parse(data []byte) (*Bundle, error) {
	if len(data) != BundleSize {
		return nil, fmt.Errorf("バンドルの大きさが違う: %d (期待 %d)", len(data), BundleSize)
	}
	for i, m := range magic {
		if data[i] != m {
			return nil, fmt.Errorf("バンドルのマジックが違う: %q", data[:8])
		}
	}
	off := 8
	lengths := make([]int, 3)
	for i := range lengths {
		lengths[i] = int(binary.LittleEndian.Uint32(data[off:]))
		off += 4
	}
	b := &Bundle{}
	sections := []*[]byte{&b.FPGA, &b.Bootstrap, &b.Validation}
	for i, want := range sectionHashes {
		if lengths[i] != want.size {
			return nil, fmt.Errorf("セクション %s の長さが違う: %d (期待 %d)", want.name, lengths[i], want.size)
		}
		body := data[off : off+lengths[i]]
		sum := sha256.Sum256(body)
		if hex.EncodeToString(sum[:]) != want.sha {
			return nil, fmt.Errorf("セクション %s の SHA-256 が manifest と合わない", want.name)
		}
		*sections[i] = append([]byte(nil), body...)
		off += lengths[i]
	}
	if off != len(data) {
		return nil, fmt.Errorf("バンドルの末尾が合わない: %d != %d", off, len(data))
	}
	return b, nil
}

// Pack は Bundle を P181A1 形式のバイト列に戻す
// （firmware_bundle.py の pack_dt181 と同じ並び）。
// 各セクションの大きさと SHA-256 が manifest と合わないものは受け付けない。
func Pack(b *Bundle) ([]byte, error) {
	sections := [][]byte{b.FPGA, b.Bootstrap, b.Validation}
	for i, want := range sectionHashes {
		body := sections[i]
		if len(body) != want.size {
			return nil, fmt.Errorf("セクション %s の長さが違う: %d (期待 %d)", want.name, len(body), want.size)
		}
		sum := sha256.Sum256(body)
		if hex.EncodeToString(sum[:]) != want.sha {
			return nil, fmt.Errorf("セクション %s の SHA-256 が manifest と合わない", want.name)
		}
	}
	out := make([]byte, 0, BundleSize)
	out = append(out, magic...)
	var lb [4]byte
	for _, body := range sections {
		binary.LittleEndian.PutUint32(lb[:], uint32(len(body)))
		out = append(out, lb[:]...)
	}
	for _, body := range sections {
		out = append(out, body...)
	}
	return out, nil
}

// Load はファイルからバンドルを読む。
func Load(path string) (*Bundle, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return b, nil
}
