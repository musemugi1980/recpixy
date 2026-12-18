# Verification plan

Test bench: PIX-DT181-PU0 (real unit) on  / 
(, USB passthrough; enumerated as 06b8:102b next to an RTL2832U).
A B-CAS card must be inserted in the DT181 for the card steps.

## Steps

1. **probe** — enumerate 06b8:102b, claim the interface, read FX2 status
   (op 7 GPIO / status reads). No FPGA load yet.
   - Pass: device answers FX2 control on EP1/0x81.
2. **FPGA load + session** — reuse the pix-userland sequence
   (`pixy_power` with the dt181.bin bitstream → `pixy_session` with the
   bundle bootstrap/validation → `pixy_certify`).
   - Pass: session established, status op 0x80 returns sane data.
3. **Card info** — send APDU `90 32 00 00 00` through the BCAS relay command
   (framing/op to be pinned down from MackPacketFPGA disassembly first).
   - Pass: response parses as B-CAS card info (system management ID, card ID).
   - Also check: relay works before tuner init / tuning (expected yes).
4. **Generic APDU relay** — arbitrary APDU in/out (e.g. card status,
   initial-setting conditions), round-trip timing measurement.
   - Note latency: it decides whether denpa cardshare-style use is viable.
5. **Tune + record** — `pixy_tuner_init`, tune a terrestrial channel, receive
   TS on 0x82, AES-CTR decrypt, verify with ffprobe (sync, TEI, continuity).
6. **BCAS during reception** — while streaming, test whether host-relayed
   APDUs still work or the FPGA owns the card exclusively.

## After verification

Feed the results into the px4_drv backend design (common/dt181):
request_firmware for dt181.bin, in-kernel session + AES-CTR TS decryption on
a pump thread, FPGA-command tuning mapped onto PTX ioctls, and the BCAS relay
mapped onto the px4 card interface.

## Progress

- 2026-12-18: real unit confirmed on  (USB descriptors recorded in
  PROTOCOL.md). Static analysis of the official library complete (protocol
  layers, BCAS relay existence, DT141 code identity). No code yet.
