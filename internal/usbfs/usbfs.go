// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980
//
// このファイルは recgvmvpfz / rechz2w の internal/usbfs を recpixy 用に
// 整えたもの。機器の探索・記述子の読み取り・インターフェース取得の
// 作法は兄弟プロジェクトとそろえてある。

// Package usbfs は Linux の usbfs（/dev/bus/usb/BBB/DDD）を ioctl で直接使う。
// libusb も cgo も使わない。
//
// DT181 は制御転送を使わず、バルク転送だけで話す（FX2 制御も EP1 の
// バルク）。ここで用意するのは機器の探索、記述子の読み取り、
// インターフェースの取得、単発バルク転送（bulk.go）、連続受信（stream.go）。
//go:build linux

package usbfs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// ioctl の番号は <linux/usbdevice_fs.h> と同じ作り方で、構造体の大きさから出す。
const (
	iocNone  = 0
	iocWrite = 1
	iocRead  = 2
)

func ioc(dir, nr, size uintptr) uintptr {
	return dir<<30 | size<<16 | uintptr('U')<<8 | nr
}

// usbdevfs_ctrltransfer
type ctrlTransfer struct {
	requestType uint8
	request     uint8
	value       uint16
	index       uint16
	length      uint16
	timeout     uint32
	data        uintptr
}

// usbdevfs_urb
type urb struct {
	typ             uint8
	endpoint        uint8
	status          int32
	flags           uint32
	buffer          uintptr
	bufferLength    int32
	actualLength    int32
	startFrame      int32
	numberOfPackets int32
	errorCount      int32
	signr           uint32
	userContext     uintptr
}

var (
	ioctlControl          = ioc(iocRead|iocWrite, 0, unsafe.Sizeof(ctrlTransfer{}))
	ioctlSubmitURB        = ioc(iocRead, 10, unsafe.Sizeof(urb{}))
	ioctlDiscardURB       = ioc(iocNone, 11, 0)
	ioctlReapURB          = ioc(iocWrite, 12, unsafe.Sizeof(uintptr(0)))
	ioctlClaimInterface   = ioc(iocRead, 15, unsafe.Sizeof(uint32(0)))
	ioctlReleaseInterface = ioc(iocRead, 16, unsafe.Sizeof(uint32(0)))
	ioctlClearHalt        = ioc(iocRead, 21, unsafe.Sizeof(uint32(0)))
	ioctlSetInterface     = ioc(iocRead, 4, unsafe.Sizeof([2]uint32{}))
)

const (
	urbTypeIso  = 0
	urbTypeBulk = 3
)

// ID は USB のベンダーと製品の番号。
type ID struct{ Vendor, Product uint16 }

func (id ID) String() string { return fmt.Sprintf("%04x:%04x", id.Vendor, id.Product) }

// DeviceRoot は usbfs の機器ファイルの置き場。試験で差し替える。
var DeviceRoot = "/dev/bus/usb"

// Find は id の機器ファイルを、バス・アドレスの順に返す。
func Find(id ID) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(DeviceRoot, "[0-9][0-9][0-9]", "[0-9][0-9][0-9]"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	var found []string
	for _, path := range paths {
		got, err := ReadID(path)
		if err == nil && got == id {
			found = append(found, path)
		}
	}
	return found, nil
}

// ReadID は機器ファイルの先頭にある機器記述子から ID を読む（開く権限がなくても読める）。
func ReadID(path string) (ID, error) {
	f, err := os.Open(path)
	if err != nil {
		return ID{}, err
	}
	defer f.Close()
	var desc [18]byte
	if n, err := f.Read(desc[:]); err != nil || n < len(desc) {
		return ID{}, fmt.Errorf("%s: 機器記述子を読めない", path)
	}
	return ID{
		Vendor:  uint16(desc[8]) | uint16(desc[9])<<8,
		Product: uint16(desc[10]) | uint16(desc[11])<<8,
	}, nil
}

func ioctl(fd int, request, arg uintptr) (uintptr, error) {
	for {
		r, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), request, arg)
		if errno == syscall.EINTR {
			continue
		}
		if errno != 0 {
			return 0, errno
		}
		return r, nil
	}
}

// Device は開いた USB 機器。
type Device struct {
	path    string
	fd      int
	claimed []uint32

	// URB の完了は reaper が一手に回収して、登録した待ち手に配る。
	// REAPURB は fd 単位でどれか 1 つの完了を返すため、回収する側が
	// 複数いると互いの完了を取り合ってしまう。回収を 1 本化することで、
	// バルク受信中でも単発転送（コマンド往復）が安全に使える。
	reapMu   sync.Mutex
	waiters  map[uintptr]chan<- uintptr
	reaperOn bool
}

// ensureReaper は完了回収の goroutine を（まだなら）始める。
func (d *Device) ensureReaper() {
	d.reapMu.Lock()
	defer d.reapMu.Unlock()
	if d.reaperOn {
		return
	}
	if d.waiters == nil {
		d.waiters = make(map[uintptr]chan<- uintptr)
	}
	d.reaperOn = true
	go d.reapLoop()
}

// reapLoop は終わった URB を回収し続け、登録された待ち手に知らせる。
func (d *Device) reapLoop() {
	for {
		var addr uintptr
		_, err := ioctl(d.fd, ioctlReapURBND, uintptr(unsafe.Pointer(&addr)))
		if err != nil {
			if err == syscall.EBADF {
				return // 機器が閉じられた
			}
			time.Sleep(time.Millisecond)
			continue
		}
		d.reapMu.Lock()
		ch, ok := d.waiters[addr]
		if ok {
			delete(d.waiters, addr)
		}
		d.reapMu.Unlock()
		if ok {
			ch <- addr // 入れ物は完了 1 回ぶんあり、必ず入る
		}
		// 登録のない完了は読み捨てる（破棄の遅れなど）。
	}
}

// registerWaiter は addr の URB の完了通知先を登録する。
// 戻り値のチャネルに、完了した URB のアドレスが 1 回だけ届く。
func (d *Device) registerWaiter(addr uintptr) chan uintptr {
	ch := make(chan uintptr, 1)
	d.registerWaiterTo(addr, ch)
	return ch
}

// registerWaiterTo は既存のチャネルを addr の完了通知先にする。
func (d *Device) registerWaiterTo(addr uintptr, ch chan<- uintptr) {
	d.ensureReaper()
	d.reapMu.Lock()
	d.waiters[addr] = ch
	d.reapMu.Unlock()
}

// unregisterWaiter は完了を待たずに登録を取り消す（最終手段用）。
func (d *Device) unregisterWaiter(addr uintptr) {
	d.reapMu.Lock()
	delete(d.waiters, addr)
	d.reapMu.Unlock()
}

// Open は機器ファイルを読み書きで開く。
func Open(path string) (*Device, error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%s を開けない: %w", path, err)
	}
	return &Device{path: path, fd: fd}, nil
}

// Path は機器ファイルの場所。
func (d *Device) Path() string { return d.path }

// Claim はインターフェースを取る。ほかのプロセスが使っていれば EBUSY で失敗する。
func (d *Device) Claim(number uint32) error {
	n := number
	if _, err := ioctl(d.fd, ioctlClaimInterface, uintptr(unsafe.Pointer(&n))); err != nil {
		return fmt.Errorf("%s のインターフェース %d を取れない: %w", d.path, number, err)
	}
	d.claimed = append(d.claimed, number)
	return nil
}

// SetInterface はインターフェースの代わりの設定を選ぶ。
func (d *Device) SetInterface(number, alternate uint32) error {
	arg := [2]uint32{number, alternate}
	if _, err := ioctl(d.fd, ioctlSetInterface, uintptr(unsafe.Pointer(&arg))); err != nil {
		return fmt.Errorf("%s のインターフェース %d の設定 %d を選べない: %w", d.path, number, alternate, err)
	}
	return nil
}

// ClearHalt はエンドポイントの停止を解く。
func (d *Device) ClearHalt(endpoint uint8) error {
	n := uint32(endpoint)
	_, err := ioctl(d.fd, ioctlClearHalt, uintptr(unsafe.Pointer(&n)))
	return err
}

// Control は制御転送を 1 回行い、受け渡したバイト数を返す。
// requestType の bit 7 が立っていれば、data に受け取る。
// DT181 のプロトコル自体は制御転送を使わないが、兄弟プロジェクトと
// 作法をそろえるため用意してある。
func (d *Device) Control(requestType, request byte, value, index uint16, data []byte, timeoutMS uint32) (int, error) {
	if len(data) > 0xffff {
		return 0, errors.New("制御転送のデータが長すぎる")
	}
	var buffer []byte
	if len(data) > 0 {
		buffer = data
	}
	xfer := ctrlTransfer{
		requestType: requestType, request: request, value: value, index: index,
		length: uint16(len(data)), timeout: timeoutMS,
	}
	if buffer != nil {
		xfer.data = uintptr(unsafe.Pointer(&buffer[0]))
	}
	n, err := ioctl(d.fd, ioctlControl, uintptr(unsafe.Pointer(&xfer)))
	// 渡したポインターは ioctl の間だけ使われる
	runtime.KeepAlive(buffer)
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// Close はインターフェースを返して閉じる。
func (d *Device) Close() error {
	for _, number := range d.claimed {
		n := number
		_, _ = ioctl(d.fd, ioctlReleaseInterface, uintptr(unsafe.Pointer(&n)))
	}
	d.claimed = nil
	return syscall.Close(d.fd)
}
