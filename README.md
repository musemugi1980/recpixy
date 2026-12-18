# recpixy

Verification tool for Pixela's "Pixy"-generation USB TV tuners — primarily the
PIX-DT181-PU0, with the PIX-DT141-PU0 in scope (its FPGA load path is the same
machine code as the DT181's).

The goal is to verify, on real hardware, the pieces needed before integrating
this device family into px4_drv:

1. FPGA bitstream load and session establishment (power sequence, RSA/AES
   handshake, certify)
2. Direct B-CAS access through the device's own APDU relay command
   (`CycloneFPGA_SendBCASCommand` in the official stack)
3. Tuning and TS reception

Planned subcommands (following the recgvmvpfz layout):

- `probe` — enumerate the device, read FX2/FPGA status
- `card` — B-CAS card info and generic APDU relay via the FPGA command channel
- `record` — tune and record TS

## Devices

| Model | USB ID | Bands | Status |
|---|---|---|---|
| PIX-DT181-PU0 | 06b8:102b | Terrestrial + BS + 110°CS | Real unit on hand |
| PIX-DT141-PU0 | unknown | Terrestrial only | No unit; host-library code verified identical to DT181 |

## Firmware

The FPGA bitstream is not part of this repository. Use the pix-userland
firmware bundle `dt181.bin` (format P181A1, 699,773 bytes = FPGA bitstream
699,673 + bootstrap 16 + validation 64), supplied at runtime.

## References

- `docs/PROTOCOL.md` — wire protocol and B-CAS relay findings
- `docs/VERIFICATION.md` — verification plan and progress
- pix-userland (Khronos31) — DT181 userland stack this work builds on
  (protocol.c / crypto.c / transport.c)
- Official StationTV LE for Mac PDLayerPixy.framework — static analysis
  (function-level comparison and disassembly notes)

## Status

Documentation only so far. Implementation language and layout are not fixed
yet (candidates: C reusing the pix-userland stack, or a Go port in the style
of recgvmvpfz).

Private repository; not for redistribution.
