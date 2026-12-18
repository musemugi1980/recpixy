package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"recpixy/internal/bcas"
	"recpixy/internal/pixy"
)

// ecmSendAfter は録画開始から ECM を送ってよいとするまでの時間。
// 「録画の数秒後」の目安。
const ecmSendAfter = 3 * time.Second

// cmdRecord は選局してからストリームを開始し、復号した TS を書き出す。
// 公式の流れに合わせ、受信開始（EP 0x82 の URB）を pixy_start より
// 先に張り、録画中は 1 秒ごとに certify でセッションを維持する。
// --bcas-test では、録画中に B-CAS リレーを定期的に叩いて
// 生きたストリームへの影響を測る。
func cmdRecord(args []string) error {
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	c := addCommon(fs)
	channel := fs.String("channel", "", "物理チャンネル（例 27、BS15）")
	out := fs.String("out", "-", "出力先ファイル（\"-\" は標準出力）")
	duration := fs.Int("duration", 10, "録画秒数（0 なら Ctrl-C まで）")
	bcasTest := fs.Bool("bcas-test", false, "録画中に B-CAS リレーを叩く（カード情報は 2 秒ごと、ECM は 1 回）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *channel == "" {
		return fmt.Errorf("--channel が必要です")
	}
	b, err := loadBundle(c)
	if err != nil {
		return err
	}
	dev, _, err := openDevice(c)
	if err != nil {
		return err
	}
	defer dev.Close()
	d := newPixy(dev, c.debug)
	if err := initialize(d, b); err != nil {
		return err
	}
	defer d.Shutdown()

	ch, status, hz, err := tuneTo(d, *channel)
	if err != nil {
		return err
	}
	printLock(ch, hz, status)
	if len(status) > 3 && status[3] == 0 {
		return fmt.Errorf("B-CAS カードが入っていません")
	}

	var w *os.File
	if *out == "-" {
		w = os.Stdout
	} else {
		f, err := os.Create(*out)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}

	if err := d.FIFOClear(); err != nil {
		return fmt.Errorf("FIFO クリア: %w", err)
	}
	// pix-userland と同じく、受信の URB を先に投げてから開始コマンドを送る
	stream, err := dev.StartStream(0x82, 16, 32768, 64)
	if err != nil {
		return err
	}
	context, err := d.Start()
	if err != nil {
		stream.Stop()
		return fmt.Errorf("ストリーム開始: %w", err)
	}
	// --bcas-test のときは、書き出した平文 TS のコピーを ECM 探しにも回す。
	// 抜き出しはメインループの中で済ませ、受信・復号の経路には触らない。
	var finder *bcas.ECMFinder
	if *bcasTest {
		finder = bcas.NewECMFinder()
	}
	var written int64
	dec, err := pixy.NewTSDecoder(context, func(p []byte) error {
		n, err := w.Write(p)
		written += int64(n)
		if err == nil && finder != nil && !finder.Found() {
			finder.Feed(append([]byte(nil), p[:n]...))
		}
		return err
	})
	if err != nil {
		stream.Stop()
		return err
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	defer signal.Stop(sig)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var bcasTicker *time.Ticker
	var bcasTick <-chan time.Time
	if *bcasTest {
		bcasTicker = time.NewTicker(2 * time.Second)
		defer bcasTicker.Stop()
		bcasTick = bcasTicker.C
	}
	var deadline <-chan time.Time
	if *duration > 0 {
		timer := time.NewTimer(time.Duration(*duration) * time.Second)
		defer timer.Stop()
		deadline = timer.C
	}

	bt := &bcasRun{finder: finder, start: time.Now()}
	fmt.Fprintf(os.Stderr, "録画中... (%d 秒)\n", *duration)
loop:
	for {
		select {
		case chunk, ok := <-stream.Chunks:
			if !ok {
				break loop
			}
			if err := dec.Feed(chunk); err != nil {
				stream.Stop()
				_ = d.Stop()
				return fmt.Errorf("TS 復号: %w", err)
			}
		case <-ticker.C:
			if err := d.Certify(); err != nil {
				stream.Stop()
				return fmt.Errorf("certify: %w", err)
			}
		case <-bcasTick:
			bt.tick(d)
		case <-deadline:
			break loop
		case <-sig:
			break loop
		}
	}
	if err := d.Stop(); err != nil {
		stream.Stop()
		return fmt.Errorf("ストリーム停止: %w", err)
	}
	stream.Stop()
	if stream.ReapError != nil {
		return fmt.Errorf("受信: %w", stream.ReapError)
	}
	st := dec.Stats
	fmt.Fprintf(os.Stderr,
		"書いたバイト数: %d（パケット %d、鍵テーブル %d、鍵切替 %d、待ち %d、再同期 %d、URB エラー %d、捨てた塊 %d）\n",
		written, st.Output, st.KeyTables, st.IVUpdates, st.Waiting, st.Resync,
		stream.Errors, stream.Dropped)
	if *bcasTest {
		fmt.Fprintf(os.Stderr, "BCAS テスト: 成功 %d、失敗 %d、ECM %s\n",
			bt.ok, bt.ng, bt.ecmSummary())
	}
	return nil
}

// bcasRun は録画中の B-CAS リレーの測定の状態。
type bcasRun struct {
	finder   *bcas.ECMFinder
	start    time.Time
	ok, ng   int    // リレーの成功・失敗の数（カード情報と ECM の合算）
	ecmSent  bool   // ECM を送ったか
	ecmCode  uint16 // ECM の返り値
	ecmKeys  bool   // ECM で鍵が返ってきたか
	ecmError string // ECM が送れなかった理由
}

// tick は 2 秒ごとの測定。カード情報を 1 回送り、ECM が見つかっていて
// 録画開始から数秒経っていれば ECM も 1 回だけ送る。
// リレーの失敗で録画は止めない（影響を見るのが目的なので記録だけする）。
func (r *bcasRun) tick(d *pixy.Device) {
	elapsed := time.Since(r.start)
	// カード情報
	start := time.Now()
	resp, err := d.BCAS(bcas.CardInfoAPDU)
	latency := time.Since(start)
	switch {
	case err != nil:
		r.ng++
		fmt.Fprintf(os.Stderr, "BCAS [%5.1f s] カード情報: %.1f ms 失敗（%v）\n",
			elapsed.Seconds(), msFloat(latency), err)
	default:
		if sw, ok := bcas.StatusWord(resp); ok && sw == 0x9000 {
			r.ok++
			fmt.Fprintf(os.Stderr, "BCAS [%5.1f s] カード情報: %.1f ms 成功（SW 9000）\n",
				elapsed.Seconds(), msFloat(latency))
		} else {
			r.ng++
			fmt.Fprintf(os.Stderr, "BCAS [%5.1f s] カード情報: %.1f ms 失敗（SW %04x）\n",
				elapsed.Seconds(), msFloat(latency), sw)
		}
	}
	// ECM は 1 回だけ
	if r.ecmSent || r.ecmError != "" || elapsed < ecmSendAfter {
		return
	}
	section := r.finder.ECM()
	if section == nil {
		return
	}
	r.ecmSent = true
	apdu, err := bcas.BuildECMAPDU(section)
	if err != nil {
		r.ecmError = err.Error()
		r.ng++
		fmt.Fprintf(os.Stderr, "BCAS [%5.1f s] ECM: APDU が組めない（%v）\n",
			elapsed.Seconds(), err)
		return
	}
	start = time.Now()
	resp, err = d.BCAS(apdu)
	latency = time.Since(start)
	if err != nil {
		r.ecmError = err.Error()
		r.ng++
		fmt.Fprintf(os.Stderr, "BCAS [%5.1f s] ECM: %.1f ms 失敗（%v）\n",
			elapsed.Seconds(), msFloat(latency), err)
		return
	}
	ans, err := bcas.ParseECMResponse(resp)
	if err != nil {
		r.ecmError = err.Error()
		r.ng++
		fmt.Fprintf(os.Stderr, "BCAS [%5.1f s] ECM: %.1f ms 応答が読めない（%v）\n",
			elapsed.Seconds(), msFloat(latency), err)
		return
	}
	r.ok++
	r.ecmCode = ans.Code
	r.ecmKeys = ans.HasKeys
	fmt.Fprintf(os.Stderr, "BCAS [%5.1f s] ECM: %.1f ms code 0x%04x 鍵 %s\n",
		elapsed.Seconds(), msFloat(latency), ans.Code, keyPresence(ans.HasKeys))
}

// ecmSummary は最後に出す ECM のまとめ。
func (r *bcasRun) ecmSummary() string {
	switch {
	case r.ecmSent && r.ecmError == "":
		return fmt.Sprintf("送信（code 0x%04x、鍵 %s）", r.ecmCode, keyPresence(r.ecmKeys))
	case r.ecmSent:
		return fmt.Sprintf("送信したが失敗（%s）", r.ecmError)
	case r.finder != nil && r.finder.Found():
		return "発見したが未送信"
	default:
		return "未発見"
	}
}

func keyPresence(has bool) string {
	if has {
		return "有"
	}
	return "無"
}

func msFloat(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}
