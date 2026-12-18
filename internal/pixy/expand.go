package pixy

// FPGA ビットストリームのビット展開（protocol.c の pixy_power 内の処理）。
//
// Cyclone のコンフィギュレーションはシリアルで、1 ビットごとに
// 「データ, データ|クロック」の 2 バイトを送る。つまり 1 バイトが
// 16 バイトに膨らむ。展開は入力 1 バイト単位で完結するので、
// チャンク境界をまたいでも結果は変わらない。

// ExpandChunk は src の各バイトを LSB 側のビットから順に展開し、
// 16 倍の長さの列を返す。
func ExpandChunk(src []byte) []byte {
	out := make([]byte, len(src)*16)
	for i, b := range src {
		for bit := 0; bit < 8; bit++ {
			v := (b >> bit) & 1
			out[16*i+2*bit] = v
			out[16*i+2*bit+1] = v | 2
		}
	}
	return out
}
