package main

import (
	"encoding/hex"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/musemugi1980/reccommon/bcas"
)

// cmdCard は FPGA 投入とセッション確立までを行い、B-CAS リレーで
// APDU を送る。選局はしない。--count で同じ APDU を繰り返し、
// 往復時間の最小・平均・最大を測る（投入とセッションは 1 回だけ）。
func cmdCard(args []string) error {
	fs := flag.NewFlagSet("card", flag.ContinueOnError)
	c := addCommon(fs)
	apduHex := fs.String("apdu", "", "送る APDU（16 進数。既定はカード情報取得 90 32 00 00 00）")
	count := fs.Int("count", 1, "APDU を送る回数")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *count < 1 {
		return fmt.Errorf("--count は 1 以上で指定すること")
	}
	apdu := bcas.CardInfoAPDU
	isDefault := *apduHex == ""
	if !isDefault {
		b, err := parseHex(*apduHex)
		if err != nil {
			return fmt.Errorf("--apdu: %w", err)
		}
		apdu = b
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

	fmt.Printf("APDU 送信: % x\n", apdu)
	var first []byte
	var durs []time.Duration
	for i := 0; i < *count; i++ {
		start := time.Now()
		resp, err := d.BCAS(apdu)
		elapsed := time.Since(start)
		if err != nil {
			if len(durs) > 0 {
				printRoundTripSummary(durs)
			}
			return fmt.Errorf("B-CAS リレー（%d 回目）: %w", i+1, err)
		}
		durs = append(durs, elapsed)
		if i == 0 {
			first = resp
		}
	}
	fmt.Printf("応答: % x\n", first)
	if isDefault {
		fmt.Printf("応答の長さ: %d バイト\n", len(first))
	}
	printRoundTripSummary(durs)
	return nil
}

// printRoundTripSummary は往復時間の回数・最小・平均・最大を出す。
func printRoundTripSummary(durs []time.Duration) {
	if len(durs) == 0 {
		return
	}
	min, max, sum := durs[0], durs[0], time.Duration(0)
	for _, d := range durs {
		if d < min {
			min = d
		}
		if d > max {
			max = d
		}
		sum += d
	}
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	fmt.Printf("往復時間: 回数 %d、最小 %.1f ms、平均 %.1f ms、最大 %.1f ms\n",
		len(durs), ms(min), ms(sum)/float64(len(durs)), ms(max))
}

// parseHex は空白と 0x を取り除いて 16 進文字列を読む。
func parseHex(s string) ([]byte, error) {
	s = strings.ReplaceAll(s, " ", "")
	s = strings.TrimPrefix(s, "0x")
	return hex.DecodeString(s)
}
