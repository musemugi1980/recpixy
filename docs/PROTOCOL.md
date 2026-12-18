# Pixy-generation protocol memo (PIX-DT181-PU0 / PIX-DT141-PU0)

Evidence grades: **confirmed** = measured on a real unit or read from code that
runs it; **code** = read from the official host library's machine code;
**deduced** = logical consequence of the code, not measured.

## USB device (DT181, real unit, confirmed 2026-12-18 on )

- VID:PID `06b8:102b`, bcdDevice 0.01, iManufacturer "PIXELA CORPORATION",
  iProduct "PIXELA HDTV Capture USB Device", no iSerial.
- 1 interface, 2 altsettings, 5 endpoints, all wMaxPacketSize 512 (USB 2.0 HS):

| Endpoint | Alt 0 | Alt 1 | Role |
|---|---|---|---|
| EP1 OUT (0x01) | bulk | bulk | FX2 control commands |
| EP1 IN (0x81) | bulk | interrupt | FX2 control responses |
| EP2 IN (0x82) | bulk | bulk | TS stream (AES-CTR encrypted) |
| EP6 IN (0x86) | bulk | interrupt | FPGA command responses |
| EP8 OUT (0x08) | bulk | bulk | FPGA bitstream upload + FPGA commands |

No kernel driver claims the device; it is driven entirely from userland
(libusb / usbfs).

## Layers

### 1. FX2 control (EP1 OUT / 0x81 IN) — code + pix-userland verified

Request frame: `[op, seq, param LE32, payload...]`, 64-byte responses.
Ops used by pix-userland's `pixy_power` / `simple`: 2, 5, 7 (GPIO read),
8, 9, 10, 11, 12 — power rails, GPIO, FPGA-config start/stop only.
**There is no card operation in the FX2 command set.**

### 2. FPGA configuration — pix-userland verified on DT181

- The FPGA is an Altera Cyclone. Its bitstream (699,673 bytes in the
  pix-userland bundle) is bit-expanded before upload: each bit becomes a
  2-byte pair `(value, value | 2)` — data plus clock — a 16x expansion,
  streamed out EP8 in chunks between FX2 ops 10 and 11/12 + GPIO toggles.
- The official library's `_FPGAConfigDataExpander` implements exactly this
  expansion (bit 1 → bytes `01 03`, bit 0 → `00 02`), and
  `_FX2_FPGAConfigStart` sends the same 6-byte op-10 command pix-userland
  uses (**code**, DT141 binary; the function is byte-identical in DT181's).

### 3. FPGA command channel (EP8 OUT / 0x86 IN) — pix-userland verified

Packet framing (`command()` in pix-userland protocol.c, MackPacketFPGA in the
official library): `[flags, seq, op, length LE32, checksum, payload...]`.
Flags: 0x80 = AES-CTR encrypted payload, 0x40 = random nonce present.
Known ops (pix-userland): 0x00/0x01 session handshake, 0x04 certify,
0x10 start, 0x11 stop, 0x80 status, 0x90 tuner-init sequence.

### 4. Session — pix-userland verified

After FPGA configuration: RSA-1024 legacy handshake (op 0 returns a 4-byte
challenge class value; op 1 carries the encrypted session material using the
bundle's 16-byte bootstrap), then `pixy_certify`. The session peer is the
configured FPGA — even authentication does not exist before the bitstream is
loaded. TS transfer then runs AES-CTR with rotating key tables.
Broadcast descrambling (B-CAS/MULTI2) is **not** done in software: the FPGA
uses the card in the device's own slot.

### 5. FPGA library decryption (how the bitstream is stored) — code

In the official app the bitstream ships as an encrypted "library":
AES-128 ECB (VenusAES mode 1; mode 0 is CTR) via `_CC_FPGACodeDecrypt`.
The 16-byte key is **not** in the app: `getCipherInfoForLibrary:` fetches it
from the device (MC_IOControl cmd 0xbc6 → `_FPGA_ControlMain` →
`CycloneFPGA_GetCipherInfo`). Because the ciphertext is one fixed blob for
all users and the returned bytes are used verbatim as the AES key, the key
must be factory-fixed per model (**deduced**). pix-userland sidesteps this by
shipping the already-decrypted bitstream in its bundle.

## Direct B-CAS access — code (official library), not yet run by us

- `_CycloneFPGA_SendBCASCommand` is a raw APDU relay: caller bytes are wrapped
  by MackPacketFPGA and sent over the FPGA command channel; the response
  payload is copied back out.
- Official use: `_B_CAS_GetCardInfo` builds the 5-byte APDU
  `90 32 00 00 00` (B-CAS CLA 0x90, INS 0x32 = card info) and parses the
  response. `_FPGA_ControlMain` also has a dispatch case passing
  caller-supplied buffers straight to SendBCASCommand, so the official stack
  exposes generic APDU relay to the app layer.
- pix-userland does **not** implement this command. The transport it needs
  (FPGA config + session) already exists there.
- Minimum sequence for card access: **bitstream upload → session → BCAS
  command**. Card access without loading the FPGA firmware is not possible:
  the relay is an FPGA-channel command and the FX2 has no card op.
  Tuner init / tuning is probably unnecessary for card-info-class access
  (**deduced**, unverified).
- Unverified: the exact MackPacketFPGA op/framing for the BCAS command;
  whether the relay is usable before/after tuning; whether host-relayed ECM
  contends with the FPGA's own card use during descrambling.

## DT141 vs DT181 — code

All 80 FPGA/USB functions in PDLayerPixy were compared at machine-code level:
41 are byte-identical, including every core load-path function
(`FPGAConfig`, `FPGAConfigDataExpander`, `FX2_FPGAConfigStart/End`,
`FX2_FPGA_ConfigDataDownload`, `MCUSBConfigDataWriteDataSync`,
`MackPacketFPGA`, `CC_FPGACodeDecrypt`); the rest differ only in call/jump
displacement bytes (normalized disassembly identical, including the 2,365-byte
`FPGA_ControlMain`). DT141's FPGA load path is the same code as DT181's.
DT141's USB ID and bitstream remain unknown (no unit).
