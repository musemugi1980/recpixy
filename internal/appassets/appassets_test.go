package appassets

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"testing"

	"recpixy/internal/bundle"
)

// 実物の公式アプリと pix-userland バンドルの場所。
// リポジトリにはメーカー由来の素材を含めないので、無ければ skip する。
const (
	testAppDir = "/home/hatch/workspace/pix-dt181/payload/StationTV LE 2 for Mac/StationTV LE.app"
	testBundle = "/home/hatch/workspace/pix-userland/firmware/dt181.bin"
)

const wantBundleSHA256 = "a8532036b2995c869f713714b85609d2d21508f8848b96e5c7528ab75f3dd7a0"

func sha256hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// syntheticMachO は LC_SEGMENT 1 本だけの最小の Mach-O（32 ビット LE）を
// 作る。セグメントは vmaddr 0x1000、fileoff 0、filesize = ファイル全体。
func syntheticMachO(t *testing.T) []byte {
	t.Helper()
	bin := make([]byte, 0x200)
	copy(bin[0:], []byte{0xce, 0xfa, 0xed, 0xfe}) // MH_MAGIC
	binary.LittleEndian.PutUint32(bin[16:], 1)    // ncmds
	binary.LittleEndian.PutUint32(bin[20:], 56)   // sizeofcmds
	// LC_SEGMENT (offset 28, 56 バイト)
	binary.LittleEndian.PutUint32(bin[28:], 1)                // cmd = LC_SEGMENT
	binary.LittleEndian.PutUint32(bin[32:], 56)               // cmdsize
	copy(bin[36:], "__TEXT")                                  // segname
	binary.LittleEndian.PutUint32(bin[52:], 0x1000)           // vmaddr
	binary.LittleEndian.PutUint32(bin[56:], 0x1000)           // vmsize
	binary.LittleEndian.PutUint32(bin[60:], 0)                // fileoff
	binary.LittleEndian.PutUint32(bin[64:], uint32(len(bin))) // filesize
	copy(bin[0x40:], "0123456789abcdef")                      // VA 0x1040 の中身
	return bin
}

func TestMappedBytes(t *testing.T) {
	bin := syntheticMachO(t)
	got, err := mappedBytes(bin, 0x1040, 16)
	if err != nil {
		t.Fatalf("mappedBytes: %v", err)
	}
	if string(got) != "0123456789abcdef" {
		t.Errorf("mappedBytes = %q", got)
	}
	// セグメントの外
	if _, err := mappedBytes(bin, 0x2000, 16); err == nil {
		t.Error("セグメント外のアドレスを受け付けてしまった")
	}
	// セグメント末尾をまたぐ
	if _, err := mappedBytes(bin, 0x1000+0x200-8, 16); err == nil {
		t.Error("セグメント末尾をまたぐ読みを受け付けてしまった")
	}
	// マジック違い
	bad := syntheticMachO(t)
	bad[0] = 0
	if _, err := mappedBytes(bad, 0x1040, 16); err == nil {
		t.Error("マジック違いを受け付けてしまった")
	}
}

// TestBuildBundleFromApp は受け入れテスト: 公式アプリから組み立てた
// バンドルが、pix-userland の dt181.bin とバイト単位で一致すること。
func TestBuildBundleFromApp(t *testing.T) {
	if _, err := os.Stat(testAppDir); err != nil {
		t.Skipf("公式アプリが無いので skip: %v", err)
	}
	b, err := BuildBundle(testAppDir)
	if err != nil {
		t.Fatalf("BuildBundle: %v", err)
	}
	sections := []struct {
		name string
		body []byte
		sha  string
	}{
		{"fpga", b.FPGA, "e481f33e9fa092593246330461ce9616be26938de4078a9a0157f8e13efd686e"},
		{"bootstrap", b.Bootstrap, "d3d17f344c73a86c158a657cb646106c84fb397157b1141aae9dc70127b45426"},
		{"validation", b.Validation, "21499c18a876951686ecb36829de7b26621428cba8d13d1e73bd7df8b10e4815"},
	}
	for _, s := range sections {
		if got := sha256hex(s.body); got != s.sha {
			t.Errorf("セクション %s の SHA-256 = %s (期待 %s)", s.name, got, s.sha)
		}
	}
	packed, err := bundle.Pack(b)
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if got := sha256hex(packed); got != wantBundleSHA256 {
		t.Errorf("組み立てたバンドルの SHA-256 = %s (期待 %s)", got, wantBundleSHA256)
	}
	ref, err := os.ReadFile(testBundle)
	if err != nil {
		t.Skipf("参照バンドルが読めないのでバイト比較は skip: %v", err)
	}
	if !bytes.Equal(packed, ref) {
		t.Errorf("組み立てたバンドルが dt181.bin とバイト単位で一致しない (長さ %d vs %d)",
			len(packed), len(ref))
	}
}

func TestBuildBundleRejects(t *testing.T) {
	if _, err := BuildBundle(t.TempDir()); err == nil {
		t.Error("アプリでないディレクトリを受け付けてしまった")
	}
}
