# デモ録画

[English](README.md) · [简体中文](README.zh-CN.md)

スクリプトどおりに Web ページを操作し、字幕付きの動画（最長 3 分）に録画します。デスクトップ幅とスマートフォン幅に対応します。`demo-recorder` スキルとプログラムは、アシスタントと、Persona が各コンピューターで起動する Agent に届きます。

## 必要なもの

- Apple シリコンの macOS、または amd64 / arm64 の Linux。
- Chromium 系ブラウザー。見つからない場合、`demo-recorder setup` がダウンロード内容と容量（106〜132 MB、展開後は最大 294 MB）を表示し、`--yes` を付けたときだけダウンロードします。ffmpeg、Node、管理者権限は不要です（最小構成の Linux ではブラウザー用のシステムライブラリが必要な場合があります）。
- ほかのコンピューターの Agent にスキルが届くのは、公式マーケットからインストールした場合か、`personad extension dev` の場合だけです。

## コマンド

| コマンド | 内容 |
| --- | --- |
| `demo-recorder record <script.json> [-o out.mp4] [--force] [--json]` | 録画し、`.sheet.jpg` と `.report.json` も書き出します。`--force` は開始前に同名の古いファイルを削除します |
| `demo-recorder check <script.json>` | スクリプトを確認し、長さを見積もります |
| `demo-recorder doctor` | ブラウザー、エンコーダー、フォント、ディスクを確認します |
| `demo-recorder setup [--font] [--yes]` | 固定バージョンのブラウザー、または Linux 用の中国語フォントをダウンロードします |
| `demo-recorder sample <dir>` | デスクトップ用とスマートフォン用のサンプルを書き出します |

スクリプトの書式は [SKILL.md](skills/demo-recorder/SKILL.md) にあります。メッセージは中国語です。`--json` では固定のエラーコードを使えます。

## スマートフォン幅

`"size": "phone"`（390×844）、または幅 360〜480・高さ 640〜932 を指定すると、Android の Chrome と同じレイアウトとタッチ操作で録画します。Safari や実機ではありません。

## Ubuntu のサンドボックス

Ubuntu 23.10 以降では、AppArmor プロファイルのないプログラムはブラウザーのサンドボックスを使えません。自分で作ったページだけなら `--no-sandbox` を付けます。それ以外は、管理者が [Chromium の説明](https://chromium.googlesource.com/chromium/src/+/main/docs/security/apparmor-userns-restrictions.md)に従ってプロファイルを追加してください（こちらでは未検証です）。

## プライバシー

- ページを開けるのは `open` と `allow` のアドレスだけです。外部サイトを書かないスクリプトでは、ローカルアドレスはすべて開けます。外部サイトを書いた場合は、ローカルアドレスも明記が必要です。ほかのサイトへ移動しようとすると、リクエストを送る前に録画を止めます。
- 画面内のメールアドレス、トークン、電話番号、身分証番号、内部アドレスを調べ、伏せ字で一覧にします。画像、背景画像、canvas、動画の中の文字は読めないので、一覧画像で確認してください。
- 何もアップロードしません。一時プロファイルと画像は、失敗や Ctrl-C の後でも削除します。強制終了で残ったものは次回の起動時に削除します。
