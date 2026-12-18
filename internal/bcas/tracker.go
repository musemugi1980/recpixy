package bcas

// ECMTracker は TS を継続的に追い、PMT から ECM の PID と ES の一覧を学び、
// ECM セクションが組み上がるたび（内容が変わったときだけ）知らせる。
// ECMFinder と違い、最初の 1 つで止まらない。parity 補正用。

// ESInfo は PMT に載っている ES（基本ストリーム）1 件。
type ESInfo struct {
	PID        int
	StreamType int
}

// parsePMTFull は PMT セクションから ECM の PID と ES の一覧を返す。
func parsePMTFull(section []byte) (ecmPIDs []int, es []ESInfo) {
	if len(section) < 12 || section[0] != 0x02 {
		return nil, nil
	}
	end := len(section) - 4 // CRC を除く
	programInfoLen := int(section[10]&0x0f)<<8 | int(section[11])
	off := 12
	if off+programInfoLen > end {
		return nil, nil
	}
	ecmPIDs = findCAECMPIDs(section[off : off+programInfoLen])
	off += programInfoLen
	for off+5 <= end {
		streamType := int(section[off])
		pid := int(section[off+1]&0x1f)<<8 | int(section[off+2])
		esInfoLen := int(section[off+3]&0x0f)<<8 | int(section[off+4])
		if off+5+esInfoLen > end {
			break
		}
		ecmPIDs = append(ecmPIDs, findCAECMPIDs(section[off+5:off+5+esInfoLen])...)
		es = append(es, ESInfo{PID: pid, StreamType: streamType})
		off += 5 + esInfoLen
	}
	return ecmPIDs, es
}

// Program は PMT 1 つぶんの情報（その番組の ECM の PID と ES の一覧）。
type Program struct {
	ECMPIDs []int
	ES      map[int]int // ES の PID → stream_type
}

// ECMTracker は TS のバイト列を食べて ECM と PMT の情報を追う。
type ECMTracker struct {
	// OnECM は新しい ECM セクション（内容が前回と違うもの）が
	// 組み上がったときに呼ばれる。第 1 引数はその ECM の PID。
	// nil なら何もしない。
	OnECM func(ecmPID int, section []byte)

	pending  []byte
	pat      sectionAssembler
	pmts     map[int]*sectionAssembler
	ecms     map[int]*sectionAssembler
	lastECM  map[int][]byte // ECM PID ごとの前回のセクション
	programs map[int]*Program
}

// NewECMTracker は空の追跡を作る。
func NewECMTracker() *ECMTracker {
	return &ECMTracker{
		pmts:     map[int]*sectionAssembler{},
		ecms:     map[int]*sectionAssembler{},
		lastECM:  map[int][]byte{},
		programs: map[int]*Program{},
	}
}

// Programs は学んだ番組の一覧（PMT の PID → 番組情報）を返す。
func (t *ECMTracker) Programs() map[int]*Program {
	out := make(map[int]*Program, len(t.programs))
	for k, v := range t.programs {
		out[k] = v
	}
	return out
}

// Feed は TS のバイト列を入れる。パケット単位で処理し、端数は持ち越す。
func (t *ECMTracker) Feed(p []byte) {
	t.pending = append(t.pending, p...)
	off := 0
	for len(t.pending)-off >= packetSize {
		t.feedPacket(t.pending[off : off+packetSize])
		off += packetSize
	}
	t.pending = append([]byte(nil), t.pending[off:]...)
}

func (t *ECMTracker) feedPacket(pkt []byte) {
	pid, pusi, payload := packetPayload(pkt)
	if payload == nil {
		return
	}
	switch {
	case pid == 0:
		for _, section := range t.pat.feed(pusi, payload) {
			for _, pmtPID := range parsePAT(section) {
				if t.pmts[pmtPID] == nil {
					t.pmts[pmtPID] = &sectionAssembler{}
				}
			}
		}
	case t.pmts[pid] != nil:
		for _, section := range t.pmts[pid].feed(pusi, payload) {
			ecmPIDs, esList := parsePMTFull(section)
			prog := t.programs[pid]
			if prog == nil {
				prog = &Program{ES: map[int]int{}}
				t.programs[pid] = prog
			}
			prog.ECMPIDs = ecmPIDs
			for _, ecmPID := range ecmPIDs {
				if t.ecms[ecmPID] == nil {
					t.ecms[ecmPID] = &sectionAssembler{}
				}
			}
			for _, e := range esList {
				prog.ES[e.PID] = e.StreamType
			}
		}
	case t.ecms[pid] != nil:
		for _, section := range t.ecms[pid].feed(pusi, payload) {
			if section[0] != 0x82 && section[0] != 0x83 {
				continue
			}
			if prev := t.lastECM[pid]; prev != nil && string(prev) == string(section) {
				continue // 同じ ECM の繰り返し
			}
			t.lastECM[pid] = append([]byte(nil), section...)
			if t.OnECM != nil {
				t.OnECM(pid, append([]byte(nil), section...))
			}
		}
	}
}
