package bcas

// 録画中の平文 TS から ECM セクションを探す抜き出し。
// PAT（PID 0）→ PMT → CA 記述子（タグ 0x09）の ECM PID、という順に辿り、
// その PID で table_id 0x82 / 0x83 のセクションが組み上がったら保持する。
// セクションの組み立てと CRC の確かめは denpa の SectionAssembler と同じ。
// 書き出し済みのバイト列のコピーを Feed に渡す前提で、受信・復号の
// 経路には触らない。

const packetSize = 188

// crc32MPEG は MPEG の CRC32（多項式 0x04C11DB7、初期値 0xFFFFFFFF、反転なし）。
func crc32MPEG(b []byte) uint32 {
	crc := uint32(0xffffffff)
	for _, v := range b {
		crc ^= uint32(v) << 24
		for i := 0; i < 8; i++ {
			if crc&0x80000000 != 0 {
				crc = crc<<1 ^ 0x04c11db7
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func sectionOK(section []byte) bool {
	if len(section) < 4 {
		return false
	}
	return crc32MPEG(section) == 0
}

// sectionAssembler は 1 つの PID のセクションを組み立てる。
type sectionAssembler struct {
	buf  []byte
	want int // 集めたい長さ。0 なら見出し待ち。
}

// feed は TS パケット 1 つのペイロードを入れ、組み上がったセクションを返す。
// pkt はパケット先頭から、payloadOff はペイロードの始まり。
func (a *sectionAssembler) feed(pusi bool, payload []byte) [][]byte {
	if pusi {
		if len(payload) < 1 {
			return nil
		}
		ptr := int(payload[0])
		if ptr+1 > len(payload) {
			return nil
		}
		payload = payload[1+ptr:]
		a.buf = nil
		a.want = 0
	}
	if len(payload) == 0 {
		return nil
	}
	a.buf = append(a.buf, payload...)
	if len(a.buf) > 8192 {
		// セクションにならないものを溜め込まないよう捨てる。
		a.buf = nil
		a.want = 0
		return nil
	}
	var out [][]byte
	for {
		if a.want == 0 {
			if len(a.buf) < 3 {
				break
			}
			a.want = 3 + int(a.buf[1]&0x0f)<<8 + int(a.buf[2])
		}
		if len(a.buf) < a.want {
			break
		}
		section := append([]byte(nil), a.buf[:a.want]...)
		a.buf = append([]byte(nil), a.buf[a.want:]...)
		a.want = 0
		if sectionOK(section) {
			out = append(out, section)
		}
	}
	return out
}

// packetPayload は TS パケットの PID・PUSI・ペイロードを返す。
// ペイロードが無ければ payload は nil。
func packetPayload(pkt []byte) (pid int, pusi bool, payload []byte) {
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

// findCAECMPIDs は記述子の並びから CA 記述子（タグ 0x09）の PID を全部返す。
func findCAECMPIDs(descs []byte) []int {
	var out []int
	for off := 0; off+2 <= len(descs); {
		tag := descs[off]
		length := int(descs[off+1])
		if off+2+length > len(descs) {
			break
		}
		if tag == 0x09 && length >= 4 {
			out = append(out, int(descs[off+4]&0x1f)<<8|int(descs[off+5]))
		}
		off += 2 + length
	}
	return out
}

// parsePAT は PAT セクションから PMT の PID の一覧を返す。
func parsePAT(section []byte) []int {
	if len(section) < 12 || section[0] != 0x00 {
		return nil
	}
	var pids []int
	end := len(section) - 4 // CRC を除く
	for off := 8; off+4 <= end; off += 4 {
		program := int(section[off])<<8 | int(section[off+1])
		if program == 0 {
			continue // NIT
		}
		pids = append(pids, int(section[off+2]&0x1f)<<8|int(section[off+3]))
	}
	return pids
}

// parsePMT は PMT セクションから ECM の PID を全部返す。
// 番組全体の記述子と、各 ES の記述子の両方を見る。
func parsePMT(section []byte) []int {
	if len(section) < 12 || section[0] != 0x02 {
		return nil
	}
	end := len(section) - 4 // CRC を除く
	programInfoLen := int(section[10]&0x0f)<<8 | int(section[11])
	off := 12
	if off+programInfoLen > end {
		return nil
	}
	pids := findCAECMPIDs(section[off : off+programInfoLen])
	off += programInfoLen
	for off+5 <= end {
		esInfoLen := int(section[off+3]&0x0f)<<8 | int(section[off+4])
		if off+5+esInfoLen > end {
			break
		}
		pids = append(pids, findCAECMPIDs(section[off+5:off+5+esInfoLen])...)
		off += 5 + esInfoLen
	}
	return pids
}

// ECMFinder は TS のバイト列を食べて ECM セクションを 1 つ探す。
type ECMFinder struct {
	pending []byte // 188 バイトに満たない端数
	pat     sectionAssembler
	pmts    map[int]*sectionAssembler
	ecms    map[int]*sectionAssembler
	ecm     []byte // 見つけた ECM セクション
}

// NewECMFinder は空の抜き出しを作る。
func NewECMFinder() *ECMFinder {
	return &ECMFinder{
		pmts: map[int]*sectionAssembler{},
		ecms: map[int]*sectionAssembler{},
	}
}

// Found は ECM セクションが見つかったかどうか。
func (f *ECMFinder) Found() bool { return f.ecm != nil }

// ECM は見つけた ECM セクションを返す。無ければ nil。
func (f *ECMFinder) ECM() []byte {
	if f.ecm == nil {
		return nil
	}
	return append([]byte(nil), f.ecm...)
}

// Feed は TS のバイト列（書き出し済みのコピー）を入れる。
// パケット単位でしか処理しないので、端数は次回に持ち越す。
// ECM が見つかったあとは何もしない。
func (f *ECMFinder) Feed(p []byte) {
	if f.ecm != nil {
		return
	}
	f.pending = append(f.pending, p...)
	off := 0
	for len(f.pending)-off >= packetSize {
		f.feedPacket(f.pending[off : off+packetSize])
		off += packetSize
		if f.ecm != nil {
			f.pending = nil
			return
		}
	}
	// 処理した分は捨てて、端数だけ残す。
	f.pending = append([]byte(nil), f.pending[off:]...)
}

func (f *ECMFinder) feedPacket(pkt []byte) {
	pid, pusi, payload := packetPayload(pkt)
	if payload == nil {
		return
	}
	switch {
	case pid == 0:
		for _, section := range f.pat.feed(pusi, payload) {
			for _, pmtPID := range parsePAT(section) {
				if f.pmts[pmtPID] == nil {
					f.pmts[pmtPID] = &sectionAssembler{}
				}
			}
		}
	case f.pmts[pid] != nil:
		for _, section := range f.pmts[pid].feed(pusi, payload) {
			for _, ecmPID := range parsePMT(section) {
				if f.ecms[ecmPID] == nil {
					f.ecms[ecmPID] = &sectionAssembler{}
				}
			}
		}
	case f.ecms[pid] != nil:
		for _, section := range f.ecms[pid].feed(pusi, payload) {
			if section[0] == 0x82 || section[0] == 0x83 {
				f.ecm = section
				return
			}
		}
	}
}
