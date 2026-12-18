// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980
//
// recgvmvpfz の internal/usbfs/bulk.go を recpixy 用に整えたもの。
// 単発のバルク転送。URB とバッファは mmap のメモリに置く。完了待ちは
// REAPURBND でポーリングし、期限が来たら DISCARD してから回収する。

//go:build linux

package usbfs

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

var (
	ioctlReapURBND = ioc(iocWrite, 13, unsafe.Sizeof(uintptr(0)))
	ioctlReset     = ioc(iocNone, 20, 0)
)

// Reset は USBDEVFS_RESET で機器をバスリセットする。
// 抜き挿し相当で、FPGA へ投入した内容は消える。発行したあと
// この Device は使えないので、閉じて探し直すこと。
func (d *Device) Reset() error {
	_, err := ioctl(d.fd, ioctlReset, 0)
	return err
}

// ErrTimeout は期限までに転送が終わらなかったことを表す。
var ErrTimeout = errors.New("usbfs: 転送がタイムアウトした")

// oneShot はバルク URB を 1 個投げ、期限まで完了を待つ。
// 戻り値は実際に転送されたバイト数。
func (d *Device) oneShot(endpoint uint8, data []byte, timeoutMS uint32) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	urbSize := int(unsafe.Sizeof(urb{}))
	urbSize = (urbSize + 63) &^ 63
	total := urbSize + len(data)
	memory, err := syscall.Mmap(-1, 0, total, syscall.PROT_READ|syscall.PROT_WRITE,
		syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		return 0, fmt.Errorf("転送の入れ物を取れない: %w", err)
	}
	defer syscall.Munmap(memory)

	u := (*urb)(unsafe.Pointer(&memory[0]))
	*u = urb{
		typ:          urbTypeBulk,
		endpoint:     endpoint,
		buffer:       uintptr(unsafe.Pointer(&memory[urbSize])),
		bufferLength: int32(len(data)),
	}
	if endpoint&0x80 == 0 {
		copy(memory[urbSize:], data)
	}
	addr := uintptr(unsafe.Pointer(u))
	ch := d.registerWaiter(addr)
	if _, err := ioctl(d.fd, ioctlSubmitURB, addr); err != nil {
		d.unregisterWaiter(addr)
		return 0, fmt.Errorf("URB を投げられない: %w", err)
	}
	timer := time.NewTimer(time.Duration(timeoutMS) * time.Millisecond)
	select {
	case <-ch:
		timer.Stop()
	case <-timer.C:
		_, _ = ioctl(d.fd, ioctlDiscardURB, addr)
		// 破棄した URB の完了は reaper が届けてくれる。少しだけ
		// 待って登録を消費し、来なければ取り消す。
		select {
		case <-ch:
		case <-time.After(500 * time.Millisecond):
			d.unregisterWaiter(addr)
		}
		runtime.KeepAlive(memory)
		return 0, ErrTimeout
	}
	runtime.KeepAlive(memory)
	if u.status != 0 {
		return 0, fmt.Errorf("転送が失敗した: %w", syscall.Errno(-u.status))
	}
	n := int(u.actualLength)
	if endpoint&0x80 != 0 {
		copy(data, memory[urbSize:urbSize+n])
	}
	return n, nil
}

// BulkWrite はバルク OUT エンドポイントへ data を全部書く。
// pix-userland の bulk は「OUT は完全な転送」を要求するので、
// 短い書き込みはエラーとして扱う。
func (d *Device) BulkWrite(endpoint uint8, data []byte, timeoutMS uint32) (int, error) {
	total := 0
	// URB 1 個は 64 KiB までに区切る。
	for total < len(data) {
		chunk := data[total:]
		if len(chunk) > 64*1024 {
			chunk = chunk[:64*1024]
		}
		n, err := d.oneShot(endpoint, chunk, timeoutMS)
		total += n
		if err != nil {
			return total, err
		}
		if n != len(chunk) {
			return total, fmt.Errorf("短い USB 書き込み: %d/%d", n, len(chunk))
		}
	}
	return total, nil
}

// BulkRead はバルク IN エンドポイントから 1 回だけ読み、
// 実際に届いたぶんを返す。
func (d *Device) BulkRead(endpoint uint8, length int, timeoutMS uint32) ([]byte, error) {
	data := make([]byte, length)
	n, err := d.oneShot(endpoint, data, timeoutMS)
	if err != nil {
		return nil, err
	}
	return data[:n], nil
}
