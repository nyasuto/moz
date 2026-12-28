#!/bin/bash
# moz-server をビルドして空のデータで起動し、その接続先を SERVER_PORT に入れて引数のコマンドを実行する。
# 使い方: scripts/with_test_server.sh ./scripts/simple_api_test.sh
#
# ポートは OS に選ばせ、サーバー自身の出力から読む。番号を決め打ちすると、起動に失敗しても、
# そのポートに残っていた別のサーバーを相手にテストが通ってしまう。
set -euo pipefail

go build -o bin/moz-server ./cmd/moz-server

WORK_DIR=$(mktemp -d)
SERVER_PID=""
cleanup() {
    if [ -n "$SERVER_PID" ]; then
        kill "$SERVER_PID" 2>/dev/null || true
        wait "$SERVER_PID" 2>/dev/null || true
    fi
    rm -rf "$WORK_DIR"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

./bin/moz-server --addr 127.0.0.1:0 --demo --data "$WORK_DIR/moz.log" >"$WORK_DIR/server.txt" 2>&1 &
SERVER_PID=$!

SERVER_PORT=""
for _ in $(seq 100); do
    SERVER_PORT=$(sed -n 's/^moz-server listening on .*:\([0-9]*\)$/\1/p' "$WORK_DIR/server.txt")
    [ -n "$SERVER_PORT" ] && break
    sleep 0.1
done
if [ -z "$SERVER_PORT" ]; then
    echo "❌ テスト用サーバーを起動できませんでした:"
    cat "$WORK_DIR/server.txt"
    exit 1
fi

export SERVER_PORT
if "$@"; then
    echo "✅ 成功: $*"
else
    echo "❌ 失敗: $*。サーバーの出力:"
    cat "$WORK_DIR/server.txt"
    exit 1
fi
