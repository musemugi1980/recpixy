# Pixy 世代 プロトコルメモ（PIX-DT181-PU0 / PIX-DT141-PU0）

根拠の強さ: **実機確認** = 実機で測った／動くコードで確認した、
**コード確認** = 公式ホストライブラリの機械語を読んだ、
**推論** = コードからの論理的帰結で未測定。

## USB デバイス（DT181、実機確認 2026-12-18・）

- VID:PID `06b8:102b`、bcdDevice 0.01、iManufacturer "PIXELA CORPORATION"、
  iProduct "PIXELA HDTV Capture USB Device"、シリアルなし。
- 1 インターフェース、alt 2 種、5 エンドポイント（全て wMaxPacketSize 512、USB 2.0 HS）:

| エンドポイント | Alt 0 | Alt 1 | 役割 |
|---|---|---|---|
| EP1 OUT (0x01) | bulk | bulk | FX2 制御コマンド |
| EP1 IN (0x81) | bulk | interrupt | FX2 制御の応答 |
| EP2 IN (0x82) | bulk | bulk | TS ストリーム（AES-CTR 暗号化） |
| EP6 IN (0x86) | bulk | interrupt | FPGA コマンドの応答 |
| EP8 OUT (0x08) | bulk | bulk | FPGA ビットストリーム投入＋FPGA コマンド |

カーネルドライバには掴まれず、ユーザランド（usbfs）から直接駆動する。

## 層構造

### 1. FX2 制御（EP1 OUT / 0x81 IN）— コード確認＋pix-userland で実機動作

要求フレーム: `[op, seq, param LE32, payload...]`、応答は 64 バイト。
pix-userland の `pixy_power` / `simple` が使う op は 2, 5, 7（GPIO 読み）、
8, 9, 10, 11, 12 — 電源・GPIO・FPGA コンフィグの開始／終了だけ。
**FX2 の命令セットにカード操作はない。**

### 2. FPGA コンフィグ — pix-userland で DT181 実機動作

- FPGA は Altera Cyclone。ビットストリーム（バンドル内 699,673 バイト）は
  投入前にビット展開する: 1 ビットを 2 バイト組 `(値, 値 | 2)`
  （データ＋クロック）に展開して 16 倍化し、FX2 の op 10 と op 11/12＋GPIO
  操作の間に EP8 へチャンクで流す。
- 公式ライブラリの `_FPGAConfigDataExpander` がまさにこの展開で
  （ビット 1 → `01 03`、0 → `00 02`）、`_FX2_FPGAConfigStart` は
  pix-userland と同じ先頭 0x0a の 6 バイトコマンドを送る
  （コード確認、DT141 のバイナリ。この関数は DT181 側とバイト同一）。

### 3. FPGA コマンドチャンネル（EP8 OUT / 0x86 IN）— pix-userland で実機動作

パケット形式（pix-userland protocol.c の `command()`、公式の MackPacketFPGA）:
`[flags, seq, op, 長さ LE32, チェックサム, payload...]`。
flags: 0x80 = ペイロードを AES-CTR 暗号化、0x40 = ランダム nonce 付き。
既知の op（pix-userland）: 0x00/0x01 セッションハンドシェイク、0x04 certify、
0x10 開始、0x11 停止、0x80 ステータス、0x90 チューナー初期化列。

### 4. セッション — pix-userland で実機動作

FPGA コンフィグ後に RSA-1024 の旧式ハンドシェイク（op 0 で 4 バイトの
チャレンジ系の値、op 1 でバンドルの bootstrap 16 バイトを使った
セッション素材の交換）を行い、`pixy_certify` まで進める。
認証の相手はコンフィグ済みの FPGA で、ビットストリーム投入前には
セッション自体が存在しない。TS 転送は AES-CTR＋鍵テーブルの回転。
放送のスクランブル解除（B-CAS/MULTI2）はソフト側では行わず、FPGA が
本体スロットのカードを使って処理する。

### 5. ビットストリームの格納形式と「ライブラリ復号」の正体 — コード確認＋実機確認

ビットストリームは暗号化されておらず、DT181 の PDLayerPixy 内に
**Base64 テキストで埋め込まれている**（ファイルオフセット 0x37ac59、
932,900 文字 → 699,673 バイト、pix-userland バンドルの fpga セクションと
バイト単位で一致。DT141 版にも同一 blob がオフセット 0x271aa0 にある）。
公式アプリは起動時にこれをデコードしてそのまま投入する。

一方 `decipherLibraryData:` / `_CC_FPGACodeDecrypt`（AES-128 ECB）による
「ライブラリ復号」の対象はビットストリームではなく、**コーデック
プラグインの実行ファイル**（AACDec / VideoDec 等 5 本）だった。
鍵 16 バイトは `getCipherInfoForLibrary:` が機器から取得する
（MC_IOControl 0xbc6 → `_FPGA_ControlMain` → GetCipherInfo = op 0x0c、
ペイロードなしで 16 バイト応答）。チューナーがライセンスドングルを
兼ねる設計で、鍵取得は FPGA 起動後にしか成功しない（実機確認:
投入前の op 0x0c はタイムアウト）。詳細は
~/workspace/pix-dt181/FIRMWARE_FREE_ANALYSIS.md。

## B-CAS への直接アクセス — 実機確認（2026-12-18、recpixy）

- `_CycloneFPGA_SendBCASCommand` は生 APDU のリレーそのもの:
  呼び出し側のバイト列を MackPacketFPGA で包んで FPGA コマンドチャンネルに
  流し、応答ペイロードをそのまま返す。
- 公式の使用例: `_B_CAS_GetCardInfo` が 5 バイトの APDU
  `90 32 00 00 00`（B-CAS 独自 CLA 0x90、INS 0x32 = カード情報取得）を
  組み立ててこのリレーで送り、応答を解析する。`_FPGA_ControlMain` の
  分岐にも、呼び出し側のバッファをそのまま SendBCASCommand に渡す
  ケースがあり、公式スタック自体がアプリ層への汎用 APDU リレーを
  公開している。
- pix-userland はこのコマンドを未実装。必要な下回り（FPGA コンフィグ＋
  セッション）は pix-userland 側に揃っている。
- カードアクセスの最小手順は **ビットストリーム投入 → セッション →
  BCAS コマンド**。ファームウェア投入なしにカードだけ触ることはできない
  （リレーは FPGA チャンネルのコマンドで、FX2 にカード op がないため）。
  カード情報の読み取り程度なら選局（チューナー初期化・チューニング）は
  不要なはず（推論、未確認）。
- op の特定（コード確認）: MackPacketFPGA の第 3 引数がパケットの
  op バイトで、ラッパーごとに固定値を渡す。ステータス=0x80、
  バージョン情報=0x90、PID フィルタ=0x8e、暗号情報=0x0c、
  **SendBCASCommand=0x14**。フレーミングは pix-userland の `command()` と
  同形式で、セッション後の flags は 0xc0。
- 実機確認（2026-12-18）: FPGA 投入→セッションの後、選局なしで
  op 0x14 に APDU `90 32 00 00 00` を送り、19 バイトの応答
  （SW 9000）が返った。
- 往復時間（実機確認 2026-12-18）: カード情報で平均 37.5 ms、
  ECM で平均 84.8 ms（いずれも同一セッション連続送信、ばらつき小）。
- 受信中のリレー（実機確認 2026-12-18）: T27 受信中にカード情報
  15 回＋ECM 1 回をすべて成功（ECM は 236.2 ms、code 0x0800、
  鍵あり）。受信側は再同期・URB エラー・欠落すべて 0 で、
  FPGA のカード占有によるリレー拒否は起きなかった。
- 未確認: BS/CS 選局時のリレー（地デジでは確認済み）。

## DT141 と DT181 の関係 — コード確認

PDLayerPixy の FPGA/USB 関連 80 関数を機械語レベルで比較した:
41 関数がバイト完全一致で、FPGA 投入の中核は全部含まれる
（`FPGAConfig`、`FPGAConfigDataExpander`、`FX2_FPGAConfigStart/End`、
`FX2_FPGA_ConfigDataDownload`、`MCUSBConfigDataWriteDataSync`、
`MackPacketFPGA`、`CC_FPGACodeDecrypt`）。残りも差分は呼び出し／ジャンプの
相対アドレス 3〜12 バイトだけで、正規化した逆アセンブルは全サンプル一致
（最大の `FPGA_ControlMain` 2,365 バイトを含む）。DT141 の FPGA 投入経路は
DT181 と同一コード。DT141 の USB ID とビットストリームは実機が無く不明。
