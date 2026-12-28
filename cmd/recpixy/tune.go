package main

import (
	"flag"
	"fmt"
	"strconv"

	"github.com/musemugi1980/reccommon/isdbt"
	"recpixy/internal/pixy"
)

func cmdTune(args []string) error {
	fs := flag.NewFlagSet("tune", flag.ContinueOnError)
	c := addCommon(fs)
	channel := fs.String("channel", "", "物理チャンネル（例 27、BS15）")
	freqKHz := fs.Int("freq-khz", 0, "中心周波数の直接指定 (kHz、地デジの UHF チャンネルへ変換。--channel より優先)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *freqKHz > 0 {
		ch, err := isdbt.UHFChannelForFreqKHz(uint32(*freqKHz))
		if err != nil {
			return err
		}
		*channel = strconv.Itoa(ch)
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
	return nil
}

// tuneTo はチューナー初期化と選局を行い、ステータス応答を返す。
func tuneTo(d *pixy.Device, channel string) (pixy.Channel, []byte, uint32, error) {
	ch, err := pixy.ParseChannel(channel, pixy.Terrestrial)
	if err != nil {
		return ch, nil, 0, err
	}
	hz, err := pixy.Frequency(ch.System, ch.Channel)
	if err != nil {
		return ch, nil, 0, err
	}
	if err := d.TunerInit(); err != nil {
		return ch, nil, 0, fmt.Errorf("チューナー初期化: %w", err)
	}
	tsid := -1
	// 公式の既定: 地上波は LNA なし、衛星はあり
	lna := ch.System != pixy.Terrestrial
	if err := d.Tune(ch.System, hz, lna, &tsid, ch.Slot); err != nil {
		return ch, nil, 0, fmt.Errorf("選局: %w", err)
	}
	status, err := d.Status()
	if err != nil {
		return ch, nil, 0, fmt.Errorf("ステータス: %w", err)
	}
	if tsid >= 0 {
		fmt.Printf("tsid: %d\n", tsid)
	}
	return ch, status, hz, nil
}

// printLock は選局結果とステータスを表示する。
func printLock(ch pixy.Channel, hz uint32, status []byte) {
	fmt.Printf("locked: system=%s channel=%d frequency=%d\n", ch.System, ch.Channel, hz)
	fmt.Printf("status: % x\n", status)
	if len(status) > 3 {
		inserted := status[3] != 0
		fmt.Printf("B-CAS カード: %v\n", map[bool]string{true: "挿入", false: "未挿入"}[inserted])
	}
}
