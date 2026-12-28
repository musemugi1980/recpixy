// coldtest は使い捨ての確認用コマンド群。
//
//	raw:    電源操作を一切せず、挿した直後の状態でチャンネルを見る
//	rails:  電源レールだけ入れてチャンネルを見る
//	loaded: 投入＋セッションまで行い、未選局の Status を見る
//	states: 投入＋セッション＋選局を状態ごとに進め、各段階の Status を見る
package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"time"

	"recpixy/internal/bundle"
	"recpixy/internal/pixy"
	"github.com/musemugi1980/reccommon/usbfs"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "coldtest:", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) < 3 {
		return fmt.Errorf("使い方: coldtest <bundle> <raw|rails|loaded|states>")
	}
	mode := os.Args[2]
	paths, err := usbfs.Find(usbfs.ID{Vendor: 0x06b8, Product: 0x102b})
	if err != nil || len(paths) == 0 {
		return fmt.Errorf("機器が見つからない: %v", err)
	}
	dev, err := usbfs.Open(paths[0])
	if err != nil {
		return err
	}
	defer dev.Close()
	if err := dev.Claim(0); err != nil {
		return fmt.Errorf("claim: %w", err)
	}
	d := pixy.New(dev)
	g0, _ := d.GPIO()
	fmt.Printf("開始時 GPIO: %02x %02x\n", g0[0], g0[1])

	switch mode {
	case "raw", "rails":
		return probeChannel(d, mode == "rails")
	case "loaded", "states":
		b, err := bundle.Load(os.Args[1])
		if err != nil {
			return err
		}
		if err := d.Power(b.FPGA); err != nil {
			return fmt.Errorf("Power: %w", err)
		}
		printStatus(d, "投入直後（セッション前）")
		if err := d.Session(b.Bootstrap, b.Validation); err != nil {
			return fmt.Errorf("Session: %w", err)
		}
		printStatus(d, "セッション後（未選局）")
		if mode == "states" {
			if err := d.TunerInit(); err != nil {
				return fmt.Errorf("TunerInit: %w", err)
			}
			printStatus(d, "チューナー初期化後")
			for _, name := range []string{"T27", "T13", "BS15"} {
				ch, err := pixy.ParseChannel(name, pixy.Terrestrial)
				if err != nil {
					return err
				}
				hz, err := pixy.Frequency(ch.System, ch.Channel)
				if err != nil {
					return err
				}
				tsid := -1
				lna := ch.System != pixy.Terrestrial
				err = d.Tune(ch.System, hz, lna, &tsid, ch.Slot)
				fmt.Printf("Tune %s: err=%v\n", name, err)
				printStatus(d, "選局後 "+name)
			}
		}
		if err := d.Shutdown(); err != nil {
			fmt.Println("Shutdown:", err)
		}
		return nil
	}
	return fmt.Errorf("未知のモード: %s", mode)
}

func printStatus(d *pixy.Device, label string) {
	st, err := d.Status()
	if err != nil {
		fmt.Printf("%s Status: 失敗 (%v)\n", label, err)
		return
	}
	fmt.Printf("%s Status: % x\n", label, st)
}

// probeChannel は FPGA 未構成の状態でコマンドチャンネルを叩く。
// rails=true なら先に電源レールだけ入れる。
func probeChannel(d *pixy.Device, rails bool) error {
	if rails {
		if err := d.PowerRails(); err != nil {
			return fmt.Errorf("PowerRails: %w", err)
		}
		fmt.Println("PowerRails 完了（コンフィグ開始・投入はしていない）")
	} else {
		fmt.Println("raw モード: 電源操作は一切しない")
	}
	for _, wait := range []time.Duration{300 * time.Millisecond, 1200 * time.Millisecond} {
		time.Sleep(wait)
		printStatus(d, fmt.Sprintf("+%v", wait))
	}
	key, err := d.Command(0x0c, nil, 0)
	if err != nil {
		fmt.Println("GetCipherInfo (op 0x0c): 失敗:", err)
	} else {
		sum := sha256.Sum256(key)
		fmt.Printf("GetCipherInfo (op 0x0c): 成功、%d バイト、sha256 先頭 %x\n", len(key), sum[:4])
		_ = os.WriteFile("/root/dt181-key.bin", key, 0o600)
	}
	if rails {
		if err := d.Shutdown(); err != nil {
			fmt.Println("Shutdown:", err)
		}
	} else {
		fmt.Println("raw モード: Shutdown せずに終える")
	}
	return nil
}
