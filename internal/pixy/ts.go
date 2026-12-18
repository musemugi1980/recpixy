package pixy

// TS ストリームの復号（transport.c の ts_decoder の移植）。
// PSI の検査（ts_check）は持たず、復号に必要な部分と数えだけを移した。
//
// ストリームは 188 バイトの TS パケット列だが、その中に機器からの
// マーカーパケットが混ざる。マーカーパケットは鍵テーブルの配布
// （フラグメント）と、使用する鍵の切替（鍵 ID と IV の提示）の 2 役で、
// 本体のパケットはスクランブルビットが立つものが AES-CTR で暗号化
// されている。鍵テーブルは context から作った encrypted_kk を
// テーブル側の鍵で復号して取り出す kk で、さらに復号される。

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	tsSize        = 188
	keyLimit      = 256
	fragmentLimit = 64
)

// marker パケットの目印（先頭 7 バイトと、その直後の 16 バイト）。
var tsMagic = [16]byte{0x61, 0xdd, 0x3c, 0x35, 0xee, 0xd8, 0x46, 0xb9,
	0x87, 0x12, 0xd6, 0xdd, 0x21, 0x08, 0xbe, 0xb3}

var markerHead = []byte{0x47, 0x00, 0x00, 0x20, 0xb7, 0x02, 0xb5}

// TSDecoder の数え（transport.c の ts_decoder のカウンタに対応）。
type TSStats struct {
	Input           uint64 // 受けたパケット数（マーカーを含む）
	Markers         uint64 // マーカーパケット数
	IVUpdates       uint64 // 鍵切替の回数
	Output          uint64 // 出したパケット数
	Resync          uint64 // 同期取り直しで読み飛ばしたバイト数
	Waiting         uint64 // 鍵が無くて捨てたパケット数
	KeyTables       uint64 // 受け取った鍵テーブルの数
	PreviousKeyUses uint64 // 前の鍵テーブルで復号した回数
}

// TSDecoder は TS ストリームの復号器。Feed に USB から届いた塊を渡すと、
// 復号済みのパケットが sink に流れる。
type TSDecoder struct {
	Stats TSStats

	encryptedKK  [16]byte
	keyIDs       [keyLimit][16]byte
	keys         [keyLimit][16]byte
	keyCount     int
	prevKeyIDs   [keyLimit][16]byte
	prevKeys     [keyLimit][16]byte
	prevKeyCount int
	table        [fragmentLimit * 158]byte
	fragment     int
	nextFragment int
	buffer       []byte
	active       bool
	failed       bool
	ctr          *ctr
	sink         func([]byte) error
}

// NewTSDecoder は Start で得た context（32 バイト）から復号器を作る。
// context の前半を、後半を鍵に暗号化したものが encrypted_kk で、
// 鍵テーブルの復号に使う。
func NewTSDecoder(context []byte, sink func([]byte) error) (*TSDecoder, error) {
	if len(context) != 32 {
		return nil, errors.New("stream context は 32 バイト")
	}
	d := &TSDecoder{sink: sink}
	kk, err := aesEncryptBlock(context[16:32], context[0:16])
	if err != nil {
		return nil, err
	}
	d.encryptedKK = kk
	return d, nil
}

// marker はマーカーパケットを処理する。
func (d *TSDecoder) marker(p []byte) error {
	d.Stats.Markers++
	if p[7]&0xf0 == 0xf0 {
		// 鍵テーブルのフラグメント
		index := int(binary.BigEndian.Uint16(p[26:]))
		last := int(binary.BigEndian.Uint16(p[28:]))
		if last >= fragmentLimit || index > last {
			return errors.New("鍵テーブルフラグメントの範囲が不正")
		}
		if index == 0 {
			d.fragment = last
			d.nextFragment = 0
		}
		if index != d.nextFragment || last != d.fragment {
			return errors.New("鍵テーブルフラグメントの順序が不正")
		}
		copy(d.table[index*158:], p[30:30+158])
		d.nextFragment++
		if index != last {
			return nil
		}
		total := (last + 1) * 158
		count := int(binary.BigEndian.Uint32(d.table[:]))
		if count > keyLimit || 36+count*32 > total {
			return errors.New("鍵テーブルの長さが不正")
		}
		// kk = encrypted_kk をテーブル先頭側の鍵で復号したもの
		kk, err := aesDecryptBlock(d.table[4:20], d.encryptedKK[:])
		if err != nil {
			return err
		}
		c, err := newCTR(kk[:], d.table[20:36], 16)
		if err != nil {
			return err
		}
		c.xor(d.table[36 : 36+count*32])
		// 機器は古い ID を捨てる前に新しいテーブルを配るので、
		// 今のテーブルは「前のテーブル」として残す。
		d.prevKeyIDs = d.keyIDs
		d.prevKeys = d.keys
		d.prevKeyCount = d.keyCount
		d.keyIDs = [keyLimit][16]byte{}
		d.keys = [keyLimit][16]byte{}
		for i := 0; i < count; i++ {
			copy(d.keyIDs[i][:], d.table[36+i*32:36+i*32+16])
			copy(d.keys[i][:], d.table[52+i*32:52+i*32+16])
		}
		d.keyCount = count
		d.Stats.KeyTables++
		d.table = [fragmentLimit * 158]byte{}
		return nil
	}
	// 鍵の切替: p+40 の鍵 ID と p+56 の IV で CTR を張り直す
	var key []byte
	for i := 0; i < d.keyCount; i++ {
		if equal16(d.keyIDs[i][:], p[40:56]) {
			key = d.keys[i][:]
			break
		}
	}
	if key == nil {
		for i := 0; i < d.prevKeyCount; i++ {
			if equal16(d.prevKeyIDs[i][:], p[40:56]) {
				key = d.prevKeys[i][:]
				d.Stats.PreviousKeyUses++
				break
			}
		}
	}
	if key == nil {
		d.active = false
		return errors.New("ストリームの鍵 ID が今と前のテーブルに無い")
	}
	c, err := newCTR(key, p[56:72], 16)
	if err != nil {
		return err
	}
	d.ctr = c
	d.active = true
	d.Stats.IVUpdates++
	return nil
}

func equal16(a, b []byte) bool {
	if len(b) < 16 {
		return false
	}
	for i := 0; i < 16; i++ {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Feed は届いた塊を 32 KiB 以下に区切って処理する（C の ts_decoder_feed）。
func (d *TSDecoder) Feed(p []byte) error {
	if d.failed {
		return errors.New("TS 復号器は既に失敗している")
	}
	for len(p) > 0 {
		take := len(p)
		if take > 32768 {
			take = 32768
		}
		if err := d.feedPart(p[:take]); err != nil {
			d.failed = true
			return err
		}
		p = p[take:]
	}
	return nil
}

func (d *TSDecoder) feedPart(p []byte) error {
	d.buffer = append(d.buffer, p...)
	off := 0
	var out []byte
	for len(d.buffer)-off >= tsSize {
		packet := d.buffer[off : off+tsSize]
		if packet[0] != 0x47 {
			// 同期の取り直し: 188 間隔で 0x47 が 3 つ並ぶ場所を探す。
			// C では packet がバッファ全体を指すので、走査は残り全体に対して行う
			// （188 バイトに切った packet で走査すると範囲外になる）。
			rest := d.buffer[off:]
			i := 1
			for i+376 < len(rest) {
				if rest[i] == 0x47 && rest[i+188] == 0x47 && rest[i+376] == 0x47 {
					break
				}
				i++
			}
			if i+376 >= len(rest) {
				if len(rest) > 376 {
					i = len(rest) - 376
				} else {
					i = 0
				}
			}
			d.Stats.Resync += uint64(i)
			d.active = false
			off += i
			if len(d.buffer)-off < 564 {
				break
			}
			continue
		}
		d.Stats.Input++
		off += tsSize
		if equalBytes(packet[:7], markerHead) && equal16(tsMagic[:], packet[8:24]) {
			if err := d.marker(packet); err != nil {
				return err
			}
			continue
		}
		sc := packet[3] >> 6
		if sc == 1 {
			if !d.active {
				d.Stats.Waiting++
				continue
			}
			d.ctr.xor(packet[4:188])
			packet[3] &= 0x3f
		}
		out = append(out, packet...)
		d.Stats.Output++
	}
	if len(out) > 0 && d.sink != nil {
		if err := d.sink(out); err != nil {
			return fmt.Errorf("TS の書き出しに失敗: %w", err)
		}
	}
	d.buffer = append(d.buffer[:0], d.buffer[off:]...)
	return nil
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
