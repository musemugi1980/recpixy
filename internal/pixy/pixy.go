// Package pixy は PIX-DT181-PU0（Pixy 世代）のプロトコルを実装する。
// pix-userland の protocol.c / crypto.c を Go に移植したもので、
// 手順・op コード・バイト順は C 版に合わせてある。
package pixy

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// エンドポイント（alt 0 の構成）
const (
	epFX2Out  = 0x01 // FX2 制御の送り
	epFX2In   = 0x81 // FX2 制御の応答
	epTSIn    = 0x82 // TS ストリーム
	epFPGAIn  = 0x86 // FPGA コマンドの応答
	epFPGAOut = 0x08 // FPGA 投入とコマンドの送り
)

// Transport はバルク転送の受け口。usbfs.Device が実装する。
// OUT は渡したバイト列を全部送ること、IN は実際に届いたぶんを返すこと。
type Transport interface {
	BulkWrite(ep uint8, data []byte, timeoutMS uint32) (int, error)
	BulkRead(ep uint8, length int, timeoutMS uint32) ([]byte, error)
}

// Device は 1 台の Pixy 機器のセッション状態。
type Device struct {
	t Transport

	fxseq     uint8    // FX2 制御の連番
	seq       uint8    // FPGA コマンドの連番
	key       [16]byte // コマンド暗号化の鍵（bootstrap → セッション鍵）
	tx        [16]byte // 送り側 CTR の状態（nonce とカウンタ）
	rx        [16]byte // 受け側 CTR の状態
	token     [4]byte  // certify のトークン
	powered   bool
	Streaming bool

	// Debug が真なら転送の記録を Log に出す。
	Debug bool
	Log   func(format string, args ...any)
}

func New(t Transport) *Device { return &Device{t: t} }

func (d *Device) logf(format string, args ...any) {
	if d.Debug && d.Log != nil {
		d.Log(format, args...)
	}
}

// bulk は pixy_io の bulk に相当する薄い包み。
func (d *Device) bulk(ep uint8, data []byte, timeoutMS uint32) ([]byte, error) {
	if ep&0x80 != 0 {
		out, err := d.t.BulkRead(ep, len(data), timeoutMS)
		if err != nil {
			return nil, fmt.Errorf("USB バルク転送に失敗: %w", err)
		}
		d.logf("bulk IN  ep=%02x %d/%d バイト", ep, len(out), len(data))
		return out, nil
	}
	n, err := d.t.BulkWrite(ep, data, timeoutMS)
	if err != nil {
		return nil, fmt.Errorf("USB バルク転送に失敗: %w", err)
	}
	if n != len(data) {
		return nil, errors.New("短い USB 書き込み")
	}
	d.logf("bulk OUT ep=%02x %d バイト", ep, n)
	return nil, nil
}

// --- FX2 制御（EP1） ---

// fx は FX2 制御コマンドを 1 回往復させる（protocol.c の fx）。
// check が真なら応答先頭のステータス 0 以外をエラーにする。
func (d *Device) fx(op uint8, param uint32, payload []byte, check bool) ([]byte, error) {
	if len(payload) > 122 {
		return nil, errors.New("FX2 の要求が長すぎる")
	}
	req := make([]byte, 6+len(payload))
	req[0] = op
	d.fxseq++
	req[1] = d.fxseq
	binary.LittleEndian.PutUint32(req[2:], param)
	copy(req[6:], payload)
	d.logf("fx op=%d param=%d payload=%d バイト", op, param, len(payload))
	if _, err := d.bulk(epFX2Out, req, 2000); err != nil {
		return nil, err
	}
	out, err := d.t.BulkRead(epFX2In, 64, 2000)
	if err != nil {
		return nil, fmt.Errorf("USB バルク転送に失敗: %w", err)
	}
	if len(out) < 6 || out[1] != d.fxseq {
		return nil, errors.New("FX2 の応答が不正")
	}
	if check && out[0] != 0 {
		return nil, errors.New("FX2 コマンドが拒否された")
	}
	return out, nil
}

// simple はステータスだけを見る fx。
func (d *Device) simple(op uint8, param uint32, payload []byte) error {
	_, err := d.fx(op, param, payload, true)
	return err
}

func (d *Device) gpioRead() ([2]byte, error) {
	var g [2]byte
	out, err := d.fx(7, 0, nil, true)
	if err != nil {
		return g, err
	}
	if len(out) < 8 {
		return g, errors.New("GPIO の応答が短い")
	}
	copy(g[:], out[6:8])
	return g, nil
}

// GPIO は GPIO の今の値を読む（probe 用に公開）。
func (d *Device) GPIO() ([2]byte, error) { return d.gpioRead() }

func (d *Device) gpioWrite(g [2]byte) error {
	return d.simple(7, 2, g[:])
}

func sleepMS(ms int) { time.Sleep(time.Duration(ms) * time.Millisecond) }

// PowerRails は Power の前半だけを行う: 電源投入と GPIO の初期操作までで、
// FPGA コンフィグ開始（simple 8/10）もビットストリーム投入もしない。
// 基板上のフラッシュから FPGA が自己構成するかどうかの確認用。
func (d *Device) PowerRails() error {
	d.powered = true
	z := []byte{0}
	if err := d.simple(2, 1, z); err != nil {
		return err
	}
	if err := d.simple(9, 0, nil); err != nil {
		return err
	}
	g, err := d.gpioRead()
	if err != nil {
		return err
	}
	g[1] &= 0x74
	if err := d.gpioWrite(g); err != nil {
		return err
	}
	sleepMS(200)
	g[1] |= 8
	if err := d.gpioWrite(g); err != nil {
		return err
	}
	sleepMS(5)
	g[0] |= 1
	if err := d.gpioWrite(g); err != nil {
		return err
	}
	sleepMS(15)
	return nil
}

// Power は FPGA へビットストリームを投入する（protocol.c の pixy_power）。
// fw はバンドルの fpga セクション（699,673 バイト）そのもの。
func (d *Device) Power(fw []byte) error {
	if len(fw) != 699673 {
		return fmt.Errorf("DT181 の FPGA の大きさは 699673 バイトでなければならない: %d", len(fw))
	}
	d.powered = true
	z := []byte{0}
	if err := d.simple(2, 1, z); err != nil {
		return err
	}
	if err := d.simple(9, 0, nil); err != nil {
		return err
	}
	g, err := d.gpioRead()
	if err != nil {
		return err
	}
	g[1] &= 0x74
	if err := d.gpioWrite(g); err != nil {
		return err
	}
	sleepMS(200)
	g[1] |= 8
	if err := d.gpioWrite(g); err != nil {
		return err
	}
	sleepMS(5)
	g[0] |= 1
	if err := d.gpioWrite(g); err != nil {
		return err
	}
	sleepMS(15)
	if err := d.simple(8, 0, nil); err != nil {
		return err
	}
	if err := d.simple(10, 0, nil); err != nil {
		return err
	}
	// ビット展開しながら EP8 へ流す。チャンクは C と同じ n>>4 バイト。
	chunk := len(fw) >> 4
	for off := 0; off < len(fw); {
		take := chunk
		if len(fw)-off < take {
			take = len(fw) - off
		}
		if _, err := d.bulk(epFPGAOut, ExpandChunk(fw[off:off+take]), 20000); err != nil {
			return err
		}
		off += take
	}
	z = []byte{1}
	if err := d.simple(11, 0, nil); err != nil {
		return err
	}
	if err := d.simple(12, 1, z); err != nil {
		return err
	}
	g, err = d.gpioRead()
	if err != nil {
		return err
	}
	sleepMS(50)
	g[1] |= 3
	if err := d.gpioWrite(g); err != nil {
		return err
	}
	g, err = d.gpioRead()
	if err != nil {
		return err
	}
	g[1] |= 0x80
	if err := d.gpioWrite(g); err != nil {
		return err
	}
	return d.simple(9, 0, nil)
}

// --- FPGA コマンドチャンネル（EP8 / 0x86） ---

// Command は FPGA コマンドを 1 回往復させ、応答ペイロードを返す
// （protocol.c の command）。
//
// パケット: [flags, (nonce 16 バイト), seq, op, 長さ LE32, チェックサム,
// payload...]。チェックサムはペイロード手前までの全バイトの合計。
// flags 0x40 = nonce 付き、0x80 = ヘッダ以降を AES-CTR 暗号化。
// 暗号化のカウンタは d.tx / d.rx に残り、次のコマンドへ続く。
func (d *Device) Command(op uint8, payload []byte, flags uint8) ([]byte, error) {
	if len(payload) > 4000 {
		return nil, errors.New("FPGA の要求が大きすぎる")
	}
	off := 2
	if flags&64 != 0 {
		off = 18
	}
	b := make([]byte, 4096)
	b[0] = flags
	if flags&64 != 0 {
		if _, err := rand.Read(d.tx[:]); err != nil {
			return nil, err
		}
		copy(b[1:], d.tx[:])
	}
	d.seq++
	b[off-1] = d.seq
	b[off] = op
	binary.LittleEndian.PutUint32(b[off+1:], uint32(len(payload)))
	var sum byte
	for i := 0; i < off+5; i++ {
		sum += b[i]
	}
	b[off+5] = sum
	copy(b[off+6:], payload)
	length := off + 6 + len(payload)
	if flags&128 != 0 {
		if length < off+16 {
			// 暗号化する範囲は最低 16 バイト。足りない分は乱数で埋める。
			if _, err := rand.Read(b[length : off+16]); err != nil {
				return nil, err
			}
			length = off + 16
		}
		c, err := newCTR(d.key[:], d.tx[:], 8)
		if err != nil {
			return nil, err
		}
		c.xor(b[off:length])
		d.tx = c.IV()
	}
	d.logf("command op=%02x flags=%02x payload=%d バイト", op, flags, len(payload))
	if _, err := d.bulk(epFPGAOut, b[:length], 2000); err != nil {
		return nil, err
	}
	resp, err := d.t.BulkRead(epFPGAIn, 4096, 3000)
	if err != nil {
		return nil, fmt.Errorf("USB バルク転送に失敗: %w", err)
	}
	if len(resp) < 1 {
		return nil, errors.New("FPGA の応答が空")
	}
	off = 2
	if resp[0]&64 != 0 {
		off = 18
	}
	if len(resp) < off+6 {
		return nil, errors.New("FPGA の応答が短い")
	}
	if resp[0]&64 != 0 {
		copy(d.rx[:], resp[1:17])
	}
	if resp[0]&128 != 0 {
		c, err := newCTR(d.key[:], d.rx[:], 8)
		if err != nil {
			return nil, err
		}
		c.xor(resp[off:])
		d.rx = c.IV()
	}
	sum = 0
	for i := 0; i < off+5; i++ {
		sum += resp[i]
	}
	if resp[off-1] != d.seq || sum != resp[off+5] {
		return nil, errors.New("FPGA 応答の連番／チェックサムが合わない")
	}
	got := int(binary.LittleEndian.Uint32(resp[off+1:]))
	if got > len(resp)-off-6 {
		return nil, errors.New("FPGA 応答の長さが不正")
	}
	if resp[off] != 0 {
		return nil, fmt.Errorf("FPGA opcode 0x%02x status %d", op, resp[off])
	}
	out := make([]byte, got)
	copy(out, resp[off+6:off+6+got])
	return out, nil
}

// Certify はセッションの維持確認（protocol.c の pixy_certify）。
// 録画中は 1 秒ごとに呼ぶのが公式の作法。
func (d *Device) Certify() error {
	p := make([]byte, 8)
	if _, err := rand.Read(p[:4]); err != nil {
		return err
	}
	copy(p[4:], d.token[:])
	r, err := d.Command(4, p, 0xc0)
	if err != nil {
		return err
	}
	if len(r) != 8 {
		return errors.New("keepalive の応答が不正")
	}
	copy(d.token[:], r[4:8])
	return nil
}

// Session は RSA ハンドシェイクと certify を行う（protocol.c の pixy_session）。
// bootstrap / validation はバンドルのセクションそのもの。
func (d *Device) Session(bootstrap, validation []byte) error {
	if len(bootstrap) != 16 || len(validation) != 64 {
		return errors.New("bootstrap は 16 バイト、validation は 64 バイト")
	}
	copy(d.key[:], bootstrap)
	p := make([]byte, 228)
	r, err := d.Command(0, nil, 0xc0)
	if err != nil {
		return err
	}
	if len(r) != 4 {
		return errors.New("セッション準備に失敗")
	}
	copy(p, r)
	mod, priv, err := rsaGenerate()
	if err != nil {
		return fmt.Errorf("セッションの RSA 生成に失敗: %w", err)
	}
	binary.LittleEndian.PutUint32(p[4:], uint32(time.Now().Unix()))
	host := make([]byte, 6)
	if _, err := rand.Read(host); err != nil {
		return err
	}
	copy(p[14:], host)
	p[14] = (p[14] & 0xfe) | 2 // ローカル管理アドレスの形にする
	copy(p[20:], mod)
	copy(p[164:], validation)
	reply, err := d.Command(1, p, 0x80)
	if err != nil {
		return err
	}
	if len(reply) != 128 {
		return errors.New("セッション応答の長さが不正")
	}
	secret, err := rsaApply(reply, priv, mod)
	if err != nil {
		return errors.New("セッション応答の RSA が不正")
	}
	// 応答の末尾 16 バイトを鍵に、p+148 の 16 バイト（ゼロ）を暗号化した
	// ものが新しいコマンド鍵になる。
	newKey, err := aesEncryptBlock(secret[112:128], p[148:164])
	if err != nil {
		return err
	}
	d.key = newKey
	if _, err := d.Command(0x90, nil, 0xc0); err != nil {
		return err
	}
	return d.Certify()
}

// Status はステータス（op 0x80）を返す。
// 応答の [3] が B-CAS カードの有無（0 で未挿入）。
func (d *Device) Status() ([]byte, error) {
	return d.Command(0x80, nil, 0xc0)
}

// FIFOClear は TS 側の FIFO を空にする（FX2 op 5）。
func (d *Device) FIFOClear() error {
	return d.simple(5, 0, nil)
}

// Start はストリームを開始し、復号に使う context（32 バイト）を返す。
func (d *Device) Start() ([]byte, error) {
	ctx, err := d.Command(0x10, nil, 0xc0)
	if err != nil {
		return nil, err
	}
	if len(ctx) != 32 {
		return nil, errors.New("ストリーム context が不正")
	}
	d.Streaming = true
	return ctx, nil
}

// Stop はストリームを止める（op 0x11）。
func (d *Device) Stop() error {
	if !d.Streaming {
		return nil
	}
	d.Streaming = false
	_, err := d.Command(0x11, nil, 0xc0)
	return err
}

// ECMSearchMode は ECM 探索モードの設定（FPGA コマンド op 0x20、1 バイト）。
// 公式ライブラリの _CycloneFPGA_SetECMSearchMode。アプリ層が渡したバイトを
// そのまま送る設計で、値の意味はアプリ側の決め事（未検証）。
// 0 で探索を止めれば、カード挿入のままスクランブル解除が止まる可能性がある。
func (d *Device) ECMSearchMode(mode byte) error {
	_, err := d.Command(0x20, []byte{mode}, 0xc0)
	return err
}

// BCAS は B-CAS カードへの APDU リレー（FPGA コマンド op 0x14）。
// 公式ライブラリの _CycloneFPGA_SendBCASCommand が MackPacketFPGA へ
// 渡す op が 0x14、flags はほかのセッションコマンドと同じ 0xc0。
// apdu をそのまま送り、応答ペイロードをそのまま返す。
func (d *Device) BCAS(apdu []byte) ([]byte, error) {
	return d.Command(0x14, apdu, 0xc0)
}

// Shutdown は電源を落とす（protocol.c の pixy_shutdown）。
func (d *Device) Shutdown() error {
	var rc error
	if d.Streaming {
		if err := d.Stop(); err != nil {
			rc = err
		}
	}
	if !d.powered {
		return rc
	}
	d.powered = false
	g, err := d.gpioRead()
	if err != nil {
		return err
	}
	for _, mask := range []byte{0x7f, 0xfd, 0xfe} {
		g[1] &= mask
		if err := d.gpioWrite(g); err != nil {
			rc = err
		}
	}
	sleepMS(15)
	g[0] &= 0xfe
	if err := d.gpioWrite(g); err != nil {
		rc = err
	}
	sleepMS(5)
	g[1] &= 0xf7
	if err := d.gpioWrite(g); err != nil {
		rc = err
	}
	if err := d.simple(12, 1, []byte{0}); err != nil {
		rc = err
	}
	d.key = [16]byte{}
	return rc
}
