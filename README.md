# recpixy

ピクセラの「Pixy」世代 USB テレビチューナー（PIX-DT181-PU0 / PIX-DT141-PU0）を
Linux で使うための開発用コマンドです。
Go だけで書いた 1 つのバイナリで、cgo・libusb を使わず、Linux の `usbfs` で
機器を直接操作します。

rechz2w / recgvmvpfz と同じ位置づけの開発用コマンドで、ふつうの録画ソフトでは
なく、機器の起動（FPGA へのビットストリーム投入）・セッション確立・選局・
ストリーム開始・B-CAS カードアクセスを 1 つずつ確かめるためのものです。

## 対応機種

| 機種 | USB ID | 放送波 | B-CAS | 詳細・動作確認 |
|---|---|---|---|---|
| PIX-DT181-PU0 | `06b8:102b` | 地デジ＋BS＋110度CS（1 チューナー） | 本体のスロット | 下の「実機確認の結果」 |
| PIX-DT141-PU0 | 不明 | 地デジのみ | 本体のスロット | 実機なし。公式ライブラリの FPGA 投入コードが DT181 と同一であることを機械語レベルで確認済み |

## 参考にしたプロジェクト

- pix-userland（DT181 / DT295 のユーザランド実装）: [Khronos31/pix-userland](https://github.com/Khronos31/pix-userland)
  - DT181 のプロトコル・暗号（protocol.c / crypto.c / transport.c）の出典
- 公式 StationTV LE for Mac の PDLayerPixy.framework（静的解析）
  - FPGA 投入経路、B-CAS リレーコマンド、ライブラリ復号方式の確認に使用

## 必要なもの

- pix-userland のファームウェアバンドル `dt181.bin`
  （形式 P181A1、699,773 バイト = FPGA ビットストリーム 699,673 ＋ bootstrap 16 ＋ validation 64）
  - ファームウェアはメーカー由来の素材なので、このリポジトリには含めていません。
    実行時にファイルで渡します。
- B-CAS カード（本体のスロットに 1 枚）

## ビルド（予定）

```bash
go build -o recpixy ./cmd/recpixy
go test ./...
```

## 使い方（予定）

```text
recpixy probe   [共通]
recpixy card    [共通] [--apdu HEX]
recpixy tune    --channel N [共通]
recpixy record  --channel N --out FILE [共通] [--duration SEC]

共通のフラグ:
  --firmware FILE   ファームウェアバンドル（dt181.bin）の場所
  --debug           USB 転送の記録を stderr に出す
  --device PATH     機器ファイル（/dev/bus/usb/BBB/DDD）。空なら自動で探す
```

## 実機確認の結果

- 2026-12-18: PIX-DT181-PU0 の実機を （）で確認。
  `06b8:102b` で列挙、デスクリプタは docs/PROTOCOL.md に記録。
  カーネルドライバには掴まれず、usbfs から素で触れる状態。
- プロトコルの静的解析（公式ライブラリの逆アセンブル）は docs/PROTOCOL.md、
  動作確認の手順と記録は docs/NOTES.md。

## 状態

ドキュメントのみ。実装はこれからです。
