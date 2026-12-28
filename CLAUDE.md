# Moz

ファイルに追記して保存するキーバリューストア。シェル版から始めて Go 版に育てている学習プロジェクト。
使い方は `README.md`、未着手の作業は GitHub Issues にある。

## コマンド

```bash
make go-build        # bin/moz と bin/moz-server をビルド
go test ./...        # 単体テストと、moz-server を起動するテスト
make quality         # lint と構文チェック
make test-api-full   # 起動したサーバーに curl で接続するテスト
make pr-ready        # quality とテストをまとめて実行
```

PR の前に `make pr-ready` を通す。REST API を触ったら `make test-api-full` も実行する。

## 構成

```
cmd/moz ─────────┬─ internal/kvstore ── internal/index
                 └─ internal/{daemon,batch,pool,query}
cmd/moz-server ─── internal/api ── internal/kvstore
```

- `legacy/` はシェル版。Go 版と同じ `moz.log` を読み書きできる状態を保つ（`scripts/compatibility_test.sh`）。
- `internal/lsm` と `AsyncKVStore` は、まだ CLI とサーバーから使われていない。
- `moz-server` の設定は `cmd/moz-server/config.go` にまとめる。オプションを変えたら README の表も直す。

## 守ること

- 成功を返した書き込みを失わない。書き込みの経路を変えるときは、`SyncWrites` のときに同期してから成功を返すことを確かめる（`internal/kvstore/durable.go`）。
- 読み戻せないキーと値は、保存前にエラーで断る（`ValidateEntry`）。行の読み方は `parseEntry` だけに書く。厳しくすると、既存のデータファイルを開けなくなることがある。
- 失ってはいけないデータは `kvstore.Open` で開く。`NewWithConfig` は排他も書きかけの行の復旧もしない。
- ログイン情報や鍵をソースに書かない。例外は `-demo` のときだけ使う公開の組み合わせ。
- `moz-server` の既定の待ち受けは `127.0.0.1` のままにする。

## 進め方

- ブランチは `feat/…`、`fix/…`、`ci/…`、`docs/…`、`deps/…` のように、内容が分かる英語の名前にする。CI が検査する。
- コミットは Conventional Commits（`feat(api): …`）。PR のタイトルは日本語で書き、同じ接頭辞を付ける。
- すべて PR を通し、CI が通ってから人がマージする。例外は、Dependabot のパッチ更新などの自動マージだけ。
- Issue は日本語で書き、`priority:` と `type:` のラベルを付ける。
- 新しいルールは、確認を取ってからこのファイルに足す。

Go と依存のバージョンは `go.mod`、CI の内容は `.github/workflows/` を正とし、この文書には書き写さない。
