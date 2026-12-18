package pixy

// チューナー／復調器の I2C 操作と選局（protocol.c 後半の移植）。
// I2C は FX2 の op 3（書き）/ op 4（読み）で中継される。
// スレーブ 24 が地上波側、25 が衛星側。

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// System は放送方式。
type System int

const (
	Terrestrial System = iota
	BS
	CS
)

func (s System) String() string {
	switch s {
	case Terrestrial:
		return "terrestrial"
	case BS:
		return "bs"
	default:
		return "cs"
	}
}

// Frequency は物理チャンネル番号から周波数（Hz）を出す
// （protocol.c の pixy_frequency）。
func Frequency(s System, ch uint) (uint32, error) {
	switch s {
	case Terrestrial:
		if ch < 13 || ch > 62 {
			return 0, errors.New("地上波チャンネルは 13..62")
		}
		return uint32(473142857 + (ch-13)*6000000), nil
	case BS:
		if ch < 1 || ch > 23 || ch&1 == 0 {
			return 0, errors.New("BS チャンネルは 1..23 の奇数")
		}
		return uint32(1049480000 + (ch-1)/2*38360000), nil
	default:
		if ch < 2 || ch > 24 || ch&1 != 0 {
			return 0, errors.New("CS チャンネルは 2..24 の偶数")
		}
		return uint32(1613000000 + (ch-2)/2*40000000), nil
	}
}

// Channel は channel.c の pix_channel（方式・物理チャンネル・スロット）。
type Channel struct {
	System  System
	Channel uint
	Slot    int // 衛星の TS スロット。指定なしは -1
}

// ParseChannel は "27" / "T27" / "BS01_0" / "CS02" の形を読む
// （channel.c の pix_channel_parse）。接頭辞が無ければ defaultSystem。
func ParseChannel(text string, defaultSystem System) (Channel, error) {
	out := Channel{System: defaultSystem, Slot: -1}
	p := text
	named := false
	switch {
	case strings.HasPrefix(p, "T"):
		out.System = Terrestrial
		p = p[1:]
		named = true
	case strings.HasPrefix(p, "BS"):
		out.System = BS
		p = p[2:]
		named = true
	case strings.HasPrefix(p, "CS"):
		out.System = CS
		p = p[2:]
		named = true
	}
	i := 0
	for i < len(p) && p[i] >= '0' && p[i] <= '9' {
		i++
	}
	if i == 0 {
		return out, fmt.Errorf("チャンネル %q が読めない", text)
	}
	ch, err := strconv.ParseUint(p[:i], 10, 32)
	if err != nil {
		return out, fmt.Errorf("チャンネル %q が読めない", text)
	}
	p = p[i:]
	out.Channel = uint(ch)
	if strings.HasPrefix(p, "_") && named && out.System != Terrestrial {
		p = p[1:]
		j := 0
		for j < len(p) && p[j] >= '0' && p[j] <= '9' {
			j++
		}
		if j == 0 {
			return out, fmt.Errorf("スロット %q が読めない", text)
		}
		n, err := strconv.ParseUint(p[:j], 10, 32)
		if err != nil || n > 7 {
			return out, fmt.Errorf("スロット %q が読めない", text)
		}
		out.Slot = int(n)
		p = p[j:]
	}
	if p != "" {
		return out, fmt.Errorf("チャンネル %q が読めない", text)
	}
	if _, err := Frequency(out.System, out.Channel); err != nil {
		return out, err
	}
	return out, nil
}

// selectTSID は衛星の TSID 一覧から選ぶ（channel.c の pix_select_tsid）。
func selectTSID(ids []byte, requested, slot int) int {
	if slot < -1 || slot > 7 || (slot >= 0 && requested >= 0) {
		return -1
	}
	for i := 0; i < 8; i++ {
		id := int(ids[i*2])*256 + int(ids[i*2+1])
		if slot >= 0 && i != slot {
			continue
		}
		if id != 0 && id != 65535 && (requested < 0 || requested == id) {
			return id
		}
	}
	return -1
}

// --- I2C（FX2 中継） ---

// i2c は応答先頭が 1（再試行）の間、最大 5 回まで繰り返す。
func (d *Device) i2c(op uint8, payload []byte) ([]byte, error) {
	for i := 0; i < 5; i++ {
		r, err := d.fx(op, uint32(len(payload)), payload, false)
		if err != nil {
			return nil, err
		}
		if r[0] == 0 {
			return r, nil
		}
		if r[0] != 1 {
			break
		}
	}
	return nil, errors.New("I2C コマンドが拒否された")
}

func (d *Device) wr(slave, reg, val uint8) error {
	_, err := d.i2c(3, []byte{2, 0, 0, 0, slave, reg, val})
	return err
}

func (d *Device) rd(slave, reg uint8, n int) ([]byte, error) {
	r, err := d.i2c(4, []byte{1, 0, uint8(n), 0, slave, reg})
	if err != nil {
		return nil, err
	}
	if len(r) < 6+n {
		return nil, errors.New("I2C の応答が短い")
	}
	return r[6 : 6+n], nil
}

func (d *Device) through(slave uint8, v []byte) error {
	if len(v) > 90 {
		return errors.New("through のデータが長すぎる")
	}
	p := make([]byte, 7+len(v))
	p[0] = uint8(len(v) + 2)
	p[4] = slave
	p[5] = 254
	p[6] = 192
	copy(p[7:], v)
	_, err := d.i2c(3, p)
	return err
}

// pairs は (レジスタ, 値) の組を順に書く。レジスタ 255 で止まる。
func (d *Device) pairs(slave uint8, p []byte) error {
	for i := 0; i+1 < len(p); i += 2 {
		if p[i] == 255 {
			break
		}
		if err := d.wr(slave, p[i], p[i+1]); err != nil {
			return err
		}
	}
	return nil
}

// 初期化テーブル（protocol.c の ofdm_init / psk_init の写し）
var ofdmInit = []byte{
	0x1, 0x0, 0x2, 0x0, 0x3, 0x0, 0x4, 0x2, 0x5, 0x0, 0x6, 0x80, 0x7, 0x0, 0x8, 0x0,
	0xc, 0x0, 0xf, 0x34, 0x11, 0x27, 0x12, 0xc, 0x13, 0x33, 0x14, 0x20, 0x15, 0x40, 0x16, 0x0,
	0x17, 0x70, 0x18, 0x31, 0x19, 0x13, 0x1a, 0x31, 0x1b, 0x13, 0x1c, 0x38, 0x1d, 0x88, 0x1e, 0xa2,
	0x1f, 0x8, 0x20, 0x0, 0x21, 0xff, 0x22, 0x80, 0x23, 0x4c, 0x24, 0x4c, 0x25, 0x0, 0x26, 0x0,
	0x27, 0xc, 0x28, 0x60, 0x29, 0x6b, 0x2a, 0x40, 0x2b, 0x40, 0x2c, 0x5a, 0x2d, 0x5, 0x2e, 0xff,
	0x2f, 0x0, 0x30, 0x20, 0x31, 0xd, 0x32, 0x21, 0x34, 0xf, 0x38, 0x0, 0x39, 0xaa, 0x3a, 0x2d,
	0x3b, 0x21, 0x3c, 0x3f, 0x3d, 0x10, 0x3e, 0x8, 0x3f, 0xc, 0x40, 0xc, 0x41, 0x0, 0x42, 0x0,
	0x43, 0x4f, 0x44, 0xff, 0x46, 0x20, 0x47, 0x0, 0x48, 0x90, 0x49, 0xe6, 0x4a, 0x2, 0x4b, 0x80,
	0x4c, 0x0, 0x4f, 0x5, 0x50, 0x0, 0x51, 0x68, 0x52, 0x20, 0x54, 0x57, 0x55, 0xf1, 0x56, 0x20,
	0x57, 0x70, 0x5c, 0x50, 0x5d, 0x0, 0x5f, 0x80, 0x70, 0x38, 0x71, 0x0, 0x72, 0x0, 0x75, 0x2,
	0x76, 0x0, 0x77, 0x1, 0x7c, 0x0, 0x7d, 0xd2, 0xba, 0x0, 0xbb, 0x0, 0xbc, 0x0, 0xc7, 0x0,
	0xe4, 0xf4, 0xec, 0x0, 0xef, 0x1,
}

var pskInit = []byte{
	0x3, 0x0, 0x4, 0x2, 0x6, 0x40, 0x7, 0x41, 0x8, 0x0, 0x9, 0x0, 0xa, 0xff, 0xc, 0x59,
	0xe, 0xf0, 0xf, 0x50, 0x10, 0xb2, 0x11, 0x0, 0x12, 0x30, 0x13, 0x80, 0x14, 0x0, 0x15, 0x0,
	0x17, 0x0, 0x1a, 0x0, 0x1b, 0x0, 0x1c, 0xa, 0x1d, 0xaa, 0x1e, 0x20, 0x1f, 0x88, 0x20, 0x0,
	0x38, 0x40, 0x39, 0x10, 0x3b, 0x90, 0x51, 0xb0, 0x52, 0x89, 0x53, 0xb3, 0x5a, 0x2d, 0x5b, 0xd3,
	0x85, 0x69, 0x87, 0x0, 0x8d, 0x0, 0xa3, 0x11, 0xa4, 0x0, 0xa5, 0x40, 0xa6, 0x4,
}

// TunerInit は復調器とチューナーの初期化列を送る
// （protocol.c の pixy_tuner_init）。
func (d *Device) TunerInit() error {
	if err := d.pairs(24, ofdmInit); err != nil {
		return err
	}
	if err := d.through(24, []byte{255}); err != nil {
		return err
	}
	sleepMS(50)
	if err := d.through(24, []byte{0x00, 0x3f, 0x02, 0, 0x03, 0x98, 4, 0, 5, 9, 6, 0x10, 0x2e, 0x15, 0x30, 0x10,
		0x45, 0x58, 0x48, 0x19, 0x52, 3, 0x53, 0x44, 0x6a, 0x4b, 0x76, 0, 0x78, 0x18, 0x7a, 0x17,
		0x85, 6}); err != nil {
		return err
	}
	if err := d.through(24, []byte{1, 1}); err != nil {
		return err
	}
	if err := d.wr(25, 1, 0x90); err != nil {
		return err
	}
	if err := d.pairs(25, pskInit); err != nil {
		return err
	}
	if err := d.through(25, []byte{9, 3}); err != nil {
		return err
	}
	if err := d.through(25, []byte{6, 0x2a, 0xe8, 0x84}); err != nil {
		return err
	}
	if err := d.through(25, []byte{0x0a, 0x20, 0x78, 0x1e, 0x0a}); err != nil {
		return err
	}
	if err := d.through(25, []byte{0x0f, 8, 0x0f}); err != nil {
		return err
	}
	if err := d.through(25, []byte{0x18, 0x40}); err != nil {
		return err
	}
	return d.through(24, []byte{4, 0})
}

// Tune は選局してロックを待つ（protocol.c の pixy_tune_slot）。
// tsid は衛星の希望 TSID（無指定は -1 を渡し、選ばれた値で書き換わる）。
// 戻り値は確定した TSID（地上波では tsid のまま）。
func (d *Device) Tune(s System, hz uint32, lna bool, tsid *int, slot int) error {
	if slot < -1 || slot > 7 || (slot >= 0 && (*tsid >= 0 || s == Terrestrial)) {
		return errors.New("衛星スロットの指定が不正")
	}
	if s == Terrestrial {
		if err := d.wr(24, 0x0f, 0x1c); err != nil {
			return err
		}
		if err := d.wr(25, 0x1c, 0xaa); err != nil {
			return err
		}
		if err := d.wr(25, 0x1f, 0xaa); err != nil {
			return err
		}
		if err := d.wr(24, 0x1e, 0xa2); err != nil {
			return err
		}
		if err := d.wr(24, 0x1f, 8); err != nil {
			return err
		}
		cur, err := d.rd(24, 0x1c, 1)
		if err != nil {
			return err
		}
		lnaVal := uint8(48)
		if lna {
			lnaVal = 32
		}
		if err := d.wr(24, 0x1c, (cur[0]&12)|lnaVal); err != nil {
			return err
		}
		// 周波数ワードの計算は C の 64 ビット演算の写し。
		const magic = 274877907
		word := uint32((uint64(magic) * uint64(hz+500) >> 32) & 536870848)
		word = uint32((uint64(magic)*uint64(word+500)>>32)>>6) & 65535
		if err := d.wr(24, 37, 0); err != nil {
			return err
		}
		if err := d.wr(24, 35, 77); err != nil {
			return err
		}
		if err := d.through(24, []byte{15, 0}); err != nil {
			return err
		}
		if err := d.through(24, []byte{12, 21}); err != nil {
			return err
		}
		if err := d.through(24, []byte{13, byte(word & 255), 14, byte(word >> 8)}); err != nil {
			return err
		}
		if err := d.through(24, []byte{31, 135, 32, 31, 33, 135, 34, 31}); err != nil {
			return err
		}
		b128 := byte(1)
		if word >= 21312 {
			b128 = 65
		}
		if err := d.through(24, []byte{128, b128}); err != nil {
			return err
		}
		if err := d.through(24, []byte{15, 1}); err != nil {
			return err
		}
		if err := d.wr(24, 1, 64); err != nil {
			return err
		}
		if err := d.wr(24, 35, 76); err != nil {
			return err
		}
		for i := 0; i < 30; i++ {
			sleepMS(100)
			a, err := d.rd(24, 128, 1)
			if err != nil {
				return err
			}
			b, err := d.rd(24, 176, 1)
			if err != nil {
				return err
			}
			if a[0]&0x28 == 0 && (b[0]&15) > 7 {
				return nil
			}
			if a[0]&128 != 0 {
				break
			}
		}
		return errors.New("信号がロックしない、または希望の衛星 TSID が無い")
	}
	// 衛星（BS/CS）
	if err := d.wr(24, 15, 0x34); err != nil {
		return err
	}
	if err := d.wr(24, 30, 0xaa); err != nil {
		return err
	}
	if err := d.wr(24, 31, 0xa8); err != nil {
		return err
	}
	if err := d.wr(25, 28, 10); err != nil {
		return err
	}
	if err := d.wr(25, 31, 0x88); err != nil {
		return err
	}
	cur, err := d.rd(24, 28, 1)
	if err != nil {
		return err
	}
	if err := d.wr(24, 28, (cur[0]&0x30)|4); err != nil {
		return err
	}
	lnaVal := uint8(6)
	if lna {
		lnaVal = 7
	}
	if err := d.wr(25, 28, lnaVal); err != nil {
		return err
	}
	th := byte(0x40)
	if lna {
		th = 0
	}
	if err := d.through(25, []byte{4, th}); err != nil {
		return err
	}
	id := *tsid
	if id < 0 {
		id = 0
	}
	if err := d.wr(25, 0x8f, uint8(id>>8)); err != nil {
		return err
	}
	if err := d.wr(25, 0x90, uint8(id)); err != nil {
		return err
	}
	mul := uint32(1)
	if hz < 1075000000 {
		mul = 2
	}
	div := uint32((uint64(hz)*uint64(mul) + 500000) / 1000000)
	var band uint8
	switch {
	case hz < 1100000000:
		band = 1
	case hz < 1200000000:
		band = 0x21
	case hz < 1400000000:
		band = 0x41
	case hz < 1500000000:
		band = 0x51
	case hz < 1600000000:
		band = 0x61
	default:
		band = 0x71
	}
	b8 := byte(0)
	if hz < 1075000000 {
		b8 = 8
	}
	if err := d.through(25, []byte{0, byte(div >> 8), byte(div & 255), band, b8}); err != nil {
		return err
	}
	if err := d.through(25, []byte{2, band | 2}); err != nil {
		return err
	}
	sleepMS(100)
	if err := d.wr(25, 3, 1); err != nil {
		return err
	}
	for i := 0; i < 20; i++ {
		sleepMS(100)
		a, err := d.rd(25, 0xc3, 1)
		if err != nil {
			return err
		}
		if a[0]&0x10 == 0 {
			ids, err := d.rd(25, 0xce, 16)
			if err != nil {
				return err
			}
			chosen := selectTSID(ids, *tsid, slot)
			if chosen < 0 {
				continue
			}
			*tsid = chosen
			if err := d.wr(25, 0x8f, uint8(chosen>>8)); err != nil {
				return err
			}
			if err := d.wr(25, 0x90, uint8(chosen)); err != nil {
				return err
			}
			sleepMS(200)
			return nil
		}
	}
	return errors.New("信号がロックしない、または希望の衛星 TSID が無い")
}
