// SPDX-License-Identifier: MIT
// Copyright (c) 2026 musemugi1980

// recpixy はピクセラの Pixy 世代 USB チューナー（PIX-DT181-PU0）を
// Linux で使う開発用コマンド。純正ソフトの手順を usbfs で直接操作する。
// ファームウェアはメーカー由来なので同梱せず、pix-userland の
// バンドル dt181.bin をフラグで渡すか、--app で公式アプリ
// StationTV LE.app から素材を組み立てる。
package main

import (
	"flag"
	"fmt"
	"os"

	"recpixy/internal/appassets"
	"recpixy/internal/bundle"
	"recpixy/internal/pixy"
	"github.com/musemugi1980/reccommon/usbfs"
)

const usage = `使い方:
  recpixy probe  [共通]
  recpixy card   [共通] [--apdu HEX] [--count N]
  recpixy tune   --channel N [共通]
  recpixy record --channel N --out FILE [共通] [--duration SEC] [--bcas-test]

共通のフラグ:
  --firmware FILE  ファームウェアバンドル（dt181.bin）の場所（既定 dt181.bin）
  --app DIR        公式アプリ StationTV LE.app の場所。指定時は --firmware の
                   代わりにアプリから素材を組み立てる
  --debug          USB 転送の記録を stderr に出す
  --device PATH    機器ファイル（/dev/bus/usb/BBB/DDD）。空なら自動で探す

チャンネルの書き方: 27 / T27（地上波）、BS15、CS04、BS01_0（スロット指定）
`

// dt181ID は PIX-DT181-PU0 の USB ID。
var dt181ID = usbfs.ID{Vendor: 0x06b8, Product: 0x102b}

type commonFlags struct {
	device   string
	firmware string
	app      string
	debug    bool
}

func addCommon(fs *flag.FlagSet) *commonFlags {
	c := &commonFlags{}
	fs.StringVar(&c.firmware, "firmware", "dt181.bin", "ファームウェアバンドルの場所")
	fs.StringVar(&c.app, "app", "", "公式アプリ StationTV LE.app の場所")
	fs.BoolVar(&c.debug, "debug", false, "USB 転送の記録を stderr に出す")
	fs.StringVar(&c.device, "device", "", "機器ファイルの場所")
	return c
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) < 1 {
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "probe":
		err = cmdProbe(args[1:])
	case "card":
		err = cmdCard(args[1:])
	case "tune":
		err = cmdTune(args[1:])
	case "record":
		err = cmdRecord(args[1:])
	case "-h", "--help", "help":
		fmt.Fprint(os.Stderr, usage)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "知らないサブコマンドです: %s\n\n%s", args[0], usage)
		return 2
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "recpixy %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

// openDevice は機器を探して開き、インターフェース 0 を取る。
// pix-userland と同じく、コンフィギュレーションは触らず alt 0 のまま使う。
func openDevice(c *commonFlags) (*usbfs.Device, string, error) {
	path := c.device
	if path == "" {
		found, err := usbfs.Find(dt181ID)
		if err != nil {
			return nil, "", err
		}
		if len(found) == 0 {
			return nil, "", fmt.Errorf("PIX-DT181-PU0 (%s) が見つからない", dt181ID)
		}
		if len(found) > 1 {
			return nil, "", fmt.Errorf("PIX-DT181-PU0 が複数あるので --device で指定すること: %v", found)
		}
		path = found[0]
	} else if id, err := usbfs.ReadID(path); err != nil {
		return nil, "", err
	} else if id != dt181ID {
		return nil, "", fmt.Errorf("%s は PIX-DT181-PU0 ではない (%s)", path, id)
	}
	dev, err := usbfs.Open(path)
	if err != nil {
		return nil, "", err
	}
	if err := dev.Claim(0); err != nil {
		dev.Close()
		return nil, "", err
	}
	return dev, path, nil
}

// newPixy は usbfs デバイスの上にプロトコル層を載せる。
func newPixy(dev *usbfs.Device, debug bool) *pixy.Device {
	d := pixy.New(dev)
	if debug {
		d.Debug = true
		d.Log = func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "debug: "+format+"\n", args...)
		}
	}
	return d
}

// loadBundle は素材を用意する。--app があれば公式アプリから組み立て、
// 無ければ --firmware のバンドルを読む。
func loadBundle(c *commonFlags) (*bundle.Bundle, error) {
	if c.app != "" {
		return appassets.BuildBundle(c.app)
	}
	return bundle.Load(c.firmware)
}

// initialize は FPGA 投入とセッション確立を行う。
func initialize(d *pixy.Device, b *bundle.Bundle) error {
	fmt.Fprintln(os.Stderr, "FPGA へビットストリームを投入しています...")
	if err := d.Power(b.FPGA); err != nil {
		return fmt.Errorf("FPGA 投入: %w", err)
	}
	if err := d.Session(b.Bootstrap, b.Validation); err != nil {
		return fmt.Errorf("セッション確立: %w", err)
	}
	return nil
}
