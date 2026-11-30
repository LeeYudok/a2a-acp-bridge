#!/bin/sh
# launchd 사용자 에이전트로 serve-a2a 를 상주시킨다(#76).
# 목표: 위임한 작업이 실행 프로세스가 죽거나 맥이 재시작돼도 완료까지 이어지게 한다.
#   serve-a2a 는 시작할 때와 -recover-interval 마다 주인 잃은 작업을 넘겨받는다.
#
# 사용법: scripts/launchd-serve-a2a.sh install | uninstall | status
#
# install 은 다음을 한다.
#   - 서버 토큰 파일이 없으면 만든다(600, 값은 출력하지 않는다).
#   - 지금 셸의 PATH 를 plist 에 담는다. launchd 의 기본 PATH 로는 agy·codex·claude 를 찾지 못한다.
#   - plist 를 쓰고 bootout → bootstrap 으로 다시 올린 뒤 /healthz 를 확인한다.
set -eu

LABEL="com.doksam.dok3orchestrator.serve-a2a"
BIN="${DOK3_BIN:-$HOME/.local/bin/dok3orchestrator}"
ADDR="${DOK3_SERVE_ADDR:-127.0.0.1:8765}"
INTERVAL="${DOK3_RECOVER_INTERVAL:-30s}"
DATA_DIR="$HOME/.local/share/dok3orchestrator"
TOKEN_FILE="$DATA_DIR/serve-a2a.token"
LOG_DIR="$HOME/Library/Logs/dok3orchestrator"
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
DOMAIN="gui/$(id -u)"

xml_escape() {
	printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'
}

write_plist() {
	mkdir -p "$(dirname "$PLIST")" "$LOG_DIR" "$DATA_DIR"
	cat >"$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>$LABEL</string>
	<key>ProgramArguments</key>
	<array>
		<string>$(xml_escape "$BIN")</string>
		<string>serve-a2a</string>
		<string>-addr</string><string>$(xml_escape "$ADDR")</string>
		<string>-recover-interval</string><string>$(xml_escape "$INTERVAL")</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>HOME</key><string>$(xml_escape "$HOME")</string>
		<key>PATH</key><string>$(xml_escape "$PATH")</string>
		<key>A2A_SERVER_TOKEN_FILE</key><string>$(xml_escape "$TOKEN_FILE")</string>
	</dict>
	<key>WorkingDirectory</key><string>$(xml_escape "$HOME")</string>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>ThrottleInterval</key><integer>10</integer>
	<key>ProcessType</key><string>Background</string>
	<key>StandardOutPath</key><string>$(xml_escape "$LOG_DIR/serve-a2a.log")</string>
	<key>StandardErrorPath</key><string>$(xml_escape "$LOG_DIR/serve-a2a.log")</string>
</dict>
</plist>
EOF
	plutil -lint "$PLIST" >/dev/null
}

ensure_token() {
	if [ ! -s "$TOKEN_FILE" ]; then
		(umask 077 && openssl rand -hex 32 >"$TOKEN_FILE")
	fi
	chmod 600 "$TOKEN_FILE"
}

wait_healthz() {
	i=0
	while [ $i -lt 20 ]; do
		code=$(curl -s -o /dev/null -w '%{http_code}' "http://$ADDR/healthz" || true)
		if [ "$code" = "200" ]; then
			echo "healthz: 200 (http://$ADDR/healthz)"
			return 0
		fi
		i=$((i + 1))
		sleep 1
	done
	echo "healthz 실패 — 로그: $LOG_DIR/serve-a2a.log" >&2
	tail -n 20 "$LOG_DIR/serve-a2a.log" >&2 || true
	return 1
}

case "${1:-}" in
install)
	[ -x "$BIN" ] || { echo "바이너리가 없다: $BIN" >&2; exit 1; }
	ensure_token
	write_plist
	launchctl bootout "$DOMAIN/$LABEL" 2>/dev/null || true
	launchctl bootstrap "$DOMAIN" "$PLIST"
	echo "설치: $PLIST"
	wait_healthz
	;;
uninstall)
	launchctl bootout "$DOMAIN/$LABEL" 2>/dev/null || true
	rm -f "$PLIST"
	echo "제거: $PLIST (토큰 파일 $TOKEN_FILE 과 로그는 남긴다)"
	;;
status)
	launchctl print "$DOMAIN/$LABEL" 2>/dev/null | grep -E '^\s*(state|pid|last exit code) =' || echo "등록되지 않음: $LABEL"
	curl -s -o /dev/null -w "healthz: %{http_code}\n" "http://$ADDR/healthz" || true
	;;
*)
	echo "사용법: $0 install | uninstall | status" >&2
	exit 2
	;;
esac
