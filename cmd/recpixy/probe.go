package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/musemugi1980/reccommon/usbfs"
)

// cmdProbe は機器の列挙と FX2 の GPIO 読みだけを行う。
// FPGA への投入はしない。
func cmdProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	c := addCommon(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	dev, path, err := openDevice(c)
	if err != nil {
		return err
	}
	defer dev.Close()

	fmt.Printf("機器: %s (%s)\n", path, dt181ID)
	if eps, err := usbfs.ReadEndpoints(path); err == nil {
		for _, ep := range eps {
			kind := "bulk"
			if ep.Interrupt {
				kind = "interrupt"
			}
			dir := "OUT"
			if ep.Address&0x80 != 0 {
				dir = "IN"
			}
			fmt.Printf("  EP %02x %s %s maxpacket=%d\n", ep.Address, dir, kind, ep.MaxPacket)
		}
	}
	d := newPixy(dev, c.debug)
	g, err := d.GPIO()
	if err != nil {
		return fmt.Errorf("GPIO 読み: %w", err)
	}
	fmt.Printf("GPIO: %02x %02x\n", g[0], g[1])
	fmt.Fprintln(os.Stderr, "probe: FX2 が応答しました（FPGA 投入はしていません）")
	return nil
}
