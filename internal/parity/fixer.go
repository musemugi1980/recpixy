// Package parity は、生 TS（スクランブルされたままの TS）を出すときに、
// FPGA が USB 転送用に上書きして消えてしまうスクランブルフラグ
// （TS ヘッダの transport_scrambling_control、偶奇の別）を、その場で
// 元の値に書き戻すための処理を持つ。
//
// 仕組み:
//   - ECM を TS から拾い、カードへリレーして odd/even 鍵を得る
//   - 映像・音声の unit start で両方の鍵を試し復号し、PES 先頭
//     (00 00 01) が復元できる方を、その区間の parity と確定する
//   - 確定するまでパケットを少し手元に留め（最大で unit 間隔ぶん）、
//     区間ごとにフラグを付けてから書き出す
//
// parity のフリップは ECM の出現タイミングと交互の規則で追えるが、
// 実測では試し復号による確定の方が単純で確実だったため、そちらを使う。
// フリップ直後から次の unit start までのパケット（周期 2 秒あたり
// 最大 1/30 秒ぶん）は、前の parity が付く可能性がある。
package parity

import (
	"github.com/musemugi1980/reccommon/bcas"
	"recpixy/internal/multi2"
)

const packetSize = 188

// maxPending は parity 未確定のまま溜めるパケットの上限。
// これを超えたら未確定のまま書き出す（メモリと遅延の歯止め）。
const maxPending = 16384

// keepPairs は ECM の PID ごとに保持する鍵ペアの数。
// 古い鍵が再び有効になることはないので、直近だけで足りる。
const keepPairs = 4

// RelayFunc は APDU をカードへ送り、応答を返す（pixy.Device.BCAS の形）。
type RelayFunc func(apdu []byte) ([]byte, error)

// Stats は補正の集計。
type Stats struct {
	Anchored  bool   // parity が一度でも確定したか
	Flips     int    // parity の切り替わり回数
	Relabeled uint64 // フラグを書き戻したパケット
	Passed    uint64 // そのまま出したパケット
	Uncertain uint64 // parity 未確定のまま出したパケット
	RelayOK   int    // ECM リレーの成功数
	RelayNG   int    // ECM リレーの失敗数
}

type keyPair struct {
	odd, even *multi2.Multi2
	oddRaw    [8]byte
	evenRaw   [8]byte
}

// Fixer は TS のバイト列を食べて、フラグを補正して書き出す。
type Fixer struct {
	relay RelayFunc
	init  bcas.CardInit
	write func(p []byte) error

	tracker  *bcas.ECMTracker
	pairs    map[int][]*keyPair // ECM の PID → 鍵ペア（古い順）
	pending  [][]byte           // 確定待ちのパケット（188 バイトずつ）
	leftover []byte             // パケットに満たない端数

	activeECMPID int // 対象番組の ECM の PID。-1 は未定
	scrambled    map[int]bool
	anchored     bool
	curPair      int // pairs[activeECMPID] の添字
	curParity    int // 2=even、3=odd
	stats        Stats
}

// New は補正器を作る。init は INT の応答から読んだシステム鍵と CBC 初期値、
// relay はカードへの APDU リレー、write は補正後の書き出し先。
func New(init bcas.CardInit, relay RelayFunc, write func(p []byte) error) *Fixer {
	f := &Fixer{
		relay:        relay,
		init:         init,
		write:        write,
		pairs:        map[int][]*keyPair{},
		activeECMPID: -1,
		scrambled:    map[int]bool{},
		curPair:      -1,
	}
	f.tracker = bcas.NewECMTracker()
	f.tracker.OnECM = f.onECM
	return f
}

// Stats は現在の集計を返す。
func (f *Fixer) Stats() Stats {
	f.stats.Anchored = f.anchored
	return f.stats
}

// onECM は新しい ECM をカードへリレーし、鍵ペアを覚える。
func (f *Fixer) onECM(ecmPID int, section []byte) {
	apdu, err := bcas.BuildECMAPDU(section)
	if err != nil {
		f.stats.RelayNG++
		return
	}
	resp, err := f.relay(apdu)
	if err != nil {
		f.stats.RelayNG++
		return
	}
	ans, err := bcas.ParseECMResponse(resp)
	if err != nil || !ans.HasKeys {
		f.stats.RelayNG++
		return
	}
	f.stats.RelayOK++
	list := f.pairs[ecmPID]
	if n := len(list); n > 0 && list[n-1].oddRaw == ans.Odd && list[n-1].evenRaw == ans.Even {
		return // 直前と同じ鍵ペア（ECM が変わっても鍵が同じことがある）
	}
	mo := multi2.NewMulti2(f.init.SystemKey, f.init.CBCInit)
	mo.SetScrambleKey(ans.Odd)
	me := multi2.NewMulti2(f.init.SystemKey, f.init.CBCInit)
	me.SetScrambleKey(ans.Even)
	list = append(list, &keyPair{odd: mo, even: me, oddRaw: ans.Odd, evenRaw: ans.Even})
	if len(list) > keepPairs {
		list = list[len(list)-keepPairs:]
		if f.activeECMPID == ecmPID && f.curPair > 0 {
			f.curPair--
		}
	}
	f.pairs[ecmPID] = list
}

// Feed は復号済み（USB 転送の暗号を解いた後）の TS のバイト列を入れる。
func (f *Fixer) Feed(p []byte) error {
	f.leftover = append(f.leftover, p...)
	off := 0
	for len(f.leftover)-off >= packetSize {
		pkt := f.leftover[off : off+packetSize]
		off += packetSize
		if err := f.feedPacket(pkt); err != nil {
			return err
		}
	}
	f.leftover = append([]byte(nil), f.leftover[off:]...)
	return nil
}

// Close は残っているパケットを現在の parity で書き出す。
func (f *Fixer) Close() error {
	if f.anchored {
		return f.flush(f.curParity)
	}
	return f.flush(0)
}

func (f *Fixer) feedPacket(pkt []byte) error {
	// 追跡（PAT/PMT/ECM）と試し復号のためにコピーを取る。
	cp := append([]byte(nil), pkt...)
	f.tracker.Feed(cp)

	pid, pusi, payload := packetParts(cp)
	if payload != nil && pusi {
		if err := f.trySegment(cp, pid, payload); err != nil {
			return err
		}
	} else {
		f.pending = append(f.pending, cp)
	}
	return f.maybeCapFlush()
}

// trySegment は AV の unit start で parity を確定し、必要なら
// 手前に溜めたパケットを前の区間の parity で書き出す。
// cp は pending に積まず、確定処理の後に新しい区間の先頭として積む。
func (f *Fixer) trySegment(cp []byte, pid int, payload []byte) error {
	prog := f.programOf(pid)
	if prog == nil || !isAV(prog.ES[pid]) || len(prog.ECMPIDs) == 0 {
		f.pending = append(f.pending, cp)
		return nil
	}
	ecmPID := prog.ECMPIDs[0]
	if f.anchored && ecmPID != f.activeECMPID {
		f.pending = append(f.pending, cp) // 対象番組が決まった後は他の番組で判定しない
		return nil
	}
	pairIdx, parity, ok := f.trial(ecmPID, payload)
	if !ok {
		f.pending = append(f.pending, cp)
		return nil
	}
	switch {
	case !f.anchored:
		// 最初の確定。ここまでの分も同じ区間とみなして同じ parity で出す。
		// scrambled を先に設定しないと、flush で誰にもフラグが付かない。
		f.activeECMPID = ecmPID
		f.scrambled = esSet(prog)
		f.anchored = true
		f.curPair, f.curParity = pairIdx, parity
		if err := f.flush(parity); err != nil {
			return err
		}
	case parity != f.curParity || pairIdx != f.curPair || ecmPID != f.activeECMPID:
		if parity != f.curParity {
			f.stats.Flips++
		}
		if err := f.flush(f.curParity); err != nil {
			return err
		}
		f.activeECMPID = ecmPID
		f.scrambled = esSet(prog)
		f.curPair, f.curParity = pairIdx, parity
	default:
		if err := f.flush(f.curParity); err != nil {
			return err
		}
	}
	f.pending = append(f.pending, cp)
	return nil
}

// trial は payload のコピーを候補鍵で試し復号し、PES 先頭が復元できる
// （鍵ペアの添字, parity）を返す。parity は 2=even、3=odd。
func (f *Fixer) trial(ecmPID int, payload []byte) (int, int, bool) {
	list := f.pairs[ecmPID]
	if len(list) == 0 {
		return 0, 0, false
	}
	// 候補の順: 現在の区間の鍵・parity → 新しい鍵ペアから順に両 parity。
	type cand struct {
		pair, parity int
	}
	var cands []cand
	seen := map[cand]bool{}
	add := func(pair, parity int) {
		c := cand{pair, parity}
		if !seen[c] {
			seen[c] = true
			cands = append(cands, c)
		}
	}
	if f.anchored && f.activeECMPID == ecmPID && f.curPair >= 0 && f.curPair < len(list) {
		add(f.curPair, f.curParity)
	}
	for i := len(list) - 1; i >= 0; i-- {
		add(i, 3)
		add(i, 2)
	}
	for _, c := range cands {
		kp := list[c.pair]
		m := kp.even
		if c.parity == 3 {
			m = kp.odd
		}
		buf := append([]byte(nil), payload...)
		m.Decrypt(buf)
		if len(buf) >= 3 && buf[0] == 0 && buf[1] == 0 && buf[2] == 1 {
			return c.pair, c.parity, true
		}
	}
	return 0, 0, false
}

// flush は pending を parity（2/3、0 なら付けない）で書き出す。
func (f *Fixer) flush(parity int) error {
	if len(f.pending) == 0 {
		return nil
	}
	out := make([]byte, 0, len(f.pending)*packetSize)
	for _, pkt := range f.pending {
		pid, _, payload := packetParts(pkt)
		if parity != 0 && payload != nil && f.scrambled[pid] {
			pkt[3] = pkt[3]&0x3f | byte(parity<<6)
			f.stats.Relabeled++
		} else {
			f.stats.Passed++
			if parity == 0 && payload != nil && f.programOf(pid) != nil {
				// ES のパケットなのに parity 未確定のまま出した。
				f.stats.Uncertain++
			}
		}
		out = append(out, pkt...)
	}
	f.pending = f.pending[:0]
	return f.write(out)
}

func (f *Fixer) maybeCapFlush() error {
	if len(f.pending) <= maxPending {
		return nil
	}
	if f.anchored {
		return f.flush(f.curParity)
	}
	return f.flush(0)
}

// programOf は ES の PID から、それを含む番組を返す。
func (f *Fixer) programOf(esPID int) *bcas.Program {
	for _, prog := range f.tracker.Programs() {
		if _, ok := prog.ES[esPID]; ok {
			return prog
		}
	}
	return nil
}

func esSet(prog *bcas.Program) map[int]bool {
	out := make(map[int]bool, len(prog.ES))
	for pid := range prog.ES {
		out[pid] = true
	}
	return out
}

// isAV は stream_type が映像・音声かどうか。
// 映像: 0x01, 0x02, 0x10, 0x1b, 0x24, 0x42 / 音声: 0x03, 0x04, 0x0f, 0x11, 0x1c
func isAV(streamType int) bool {
	switch streamType {
	case 0x01, 0x02, 0x10, 0x1b, 0x24, 0x42, 0x03, 0x04, 0x0f, 0x11, 0x1c:
		return true
	}
	return false
}

// packetParts は TS パケットの PID・PUSI・ペイロードを返す。
func packetParts(pkt []byte) (pid int, pusi bool, payload []byte) {
	if len(pkt) < packetSize || pkt[0] != 0x47 {
		return 0, false, nil
	}
	pusi = pkt[1]&0x40 != 0
	pid = int(pkt[1]&0x1f)<<8 | int(pkt[2])
	afc := (pkt[3] >> 4) & 0x03
	if afc == 0 || afc == 2 {
		return pid, pusi, nil
	}
	off := 4
	if afc == 3 {
		off += 1 + int(pkt[4])
	}
	if off > packetSize {
		return pid, pusi, nil
	}
	return pid, pusi, pkt[off:]
}
