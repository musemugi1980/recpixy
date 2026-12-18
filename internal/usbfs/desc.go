// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980
//
// recgvmvpfz の internal/usbfs/desc.go を recpixy 用に整えたもの。

//go:build linux

package usbfs

import (
	"fmt"
	"os"
)

// Endpoint はコンフィギュレーション記述子から読んだエンドポイント。
type Endpoint struct {
	Address   uint8 // bit7: 1=IN、bit3..0: 番号
	Interrupt bool  // true: 割り込み転送、false: バルク転送
	MaxPacket int
}

// ReadEndpoints は機器ファイルの記述子列をたどり、最初に見つかる
// インターフェース（alt 0）のエンドポイントを返す。
func ReadEndpoints(path string) ([]Endpoint, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw := make([]byte, 4096)
	n, err := f.Read(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: 記述子を読めない: %w", path, err)
	}
	raw = raw[:n]
	var eps []Endpoint
	seenInterface := false
	for off := 0; off+2 <= len(raw); {
		l, typ := int(raw[off]), raw[off+1]
		if l < 2 || off+l > len(raw) {
			break
		}
		switch typ {
		case 4: // インターフェース記述子
			if seenInterface {
				return eps, nil // 最初のインターフェースだけ
			}
			seenInterface = true
		case 5: // エンドポイント記述子
			if seenInterface && l >= 7 {
				ep := Endpoint{
					Address:   raw[off+2],
					Interrupt: raw[off+3]&0x03 == 0x03,
					MaxPacket: int(raw[off+4]) | int(raw[off+5])<<8,
				}
				eps = append(eps, ep)
			}
		}
		off += l
	}
	if len(eps) == 0 {
		return nil, fmt.Errorf("%s: エンドポイントが見つからない", path)
	}
	return eps, nil
}
