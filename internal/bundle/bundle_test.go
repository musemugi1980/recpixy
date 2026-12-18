package bundle

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// 実物のバンドル（pix-userland の firmware/dt181.bin）で検証する。
// リポジトリにはメーカー由来のバンドルを含めないので、無ければ skip する。
func realBundlePath() string {
	// internal/bundle から見て ~/workspace/pix-userland/firmware/dt181.bin
	return filepath.Join("..", "..", "..", "pix-userland", "firmware", "dt181.bin")
}

func TestParseRealBundle(t *testing.T) {
	path := realBundlePath()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("実バンドルが無いので skip: %v", err)
	}
	// バンドル全体の SHA-256（manifest.json の dt181.sha256）
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != "a8532036b2995c869f713714b85609d2d21508f8848b96e5c7528ab75f3dd7a0" {
		t.Errorf("バンドル全体の SHA-256 = %s", got)
	}
	b, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(b.FPGA) != 699673 || len(b.Bootstrap) != 16 || len(b.Validation) != 64 {
		t.Errorf("セクションの大きさ: fpga=%d bootstrap=%d validation=%d",
			len(b.FPGA), len(b.Bootstrap), len(b.Validation))
	}
	fpga := sha256.Sum256(b.FPGA)
	if got := hex.EncodeToString(fpga[:]); got != "e481f33e9fa092593246330461ce9616be26938de4078a9a0157f8e13efd686e" {
		t.Errorf("fpga セクションの SHA-256 = %s", got)
	}
}

func TestPackRoundTrip(t *testing.T) {
	path := realBundlePath()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("実バンドルが無いので skip: %v", err)
	}
	b, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	packed, err := Pack(b)
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if len(packed) != len(data) {
		t.Fatalf("Pack の大きさ = %d (期待 %d)", len(packed), len(data))
	}
	for i := range data {
		if packed[i] != data[i] {
			t.Fatalf("Pack が実バンドルと違う (offset %d)", i)
		}
	}
}

func TestPackRejects(t *testing.T) {
	if _, err := Pack(&Bundle{}); err == nil {
		t.Error("空のセクションを受け付けてしまった")
	}
}

func TestParseRejects(t *testing.T) {
	if _, err := Parse([]byte("short")); err == nil {
		t.Error("短い入力を受け付けてしまった")
	}
	data := make([]byte, BundleSize)
	copy(data, magic)
	if _, err := Parse(data); err == nil {
		t.Error("セクション長が 0 の入力を受け付けてしまった")
	}
}
